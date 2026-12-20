"""Isolated v1.0.7 -> candidate -> read-only v1.0.7 -> candidate recovery."""
import io
import json
import os
import secrets
import shutil
import sqlite3
import sys
import tempfile
import time
import zipfile
from contextlib import closing
from pathlib import Path

from smoke import api, check_files, png, request, running, upload


def sql_data(directory):
    boot = json.loads((directory / 'boot.json').read_text())
    assert boot['driver'] == 'sqlite'
    database = Path(boot['sqlite_path']).resolve()
    assert database.is_relative_to(directory.resolve()) and database.is_file()
    return boot, database


def audit_state(path):
    with closing(sqlite3.connect(path.resolve().as_uri() + '?mode=ro', uri=True)) as sql:
        assert sql.execute('PRAGMA quick_check').fetchall() == [('ok',)]
        settings = json.loads(sql.execute("SELECT v FROM settings WHERE k='system'").fetchone()[0])
        revisions = sql.execute('SELECT id,tg_admin_revision,tg_target_revision FROM users ORDER BY id').fetchall()
        audit = sql.execute('SELECT actor_id,target_id,action,old_value,new_value,result FROM tg_admin_audit').fetchall()
        policy = {k: settings[k] for k in ('tg_admin_enabled', 'tg_admin_epoch', 'tg_admin_write_enabled', 'tg_admin_write_epoch')}
        return policy, revisions, audit


def insert_offline_state(database, ids):
    with closing(sqlite3.connect(database)) as sql, sql:
        settings = json.loads(sql.execute("SELECT v FROM settings WHERE k='system'").fetchone()[0])
        assert not settings.get('tg_admin_enabled') and not settings.get('tg_admin_write_enabled')
        # Never enable Telegram itself. Set persisted fixtures only to check recovery.
        settings.update(tg_bot_enabled=False, tg_bot_token='', tg_admin_enabled=True,
                        tg_admin_epoch='offline-read-generation', tg_admin_write_enabled=True,
                        tg_admin_write_epoch='offline-write-generation')
        sql.execute("UPDATE settings SET v=? WHERE k='system'", (json.dumps(settings),))
        sql.execute('UPDATE users SET tg_admin_revision=3, tg_target_revision=7 WHERE id=?', (ids[1],))
        sql.execute("INSERT INTO tg_admin_audit (actor_id,target_id,action,old_value,new_value,result,created_at) VALUES (?,?,'quota','1','2','applied',1)", ids)


def copy_sqlite_instance(source, copy, relative_db, original_uploads):
    shutil.copytree(source, copy, ignore=shutil.ignore_patterns(relative_db.name+'-wal', relative_db.name+'-shm'))
    config = copy / 'boot.json'
    boot = json.loads(config.read_text())
    assert boot['driver'] == 'sqlite'
    db = copy / relative_db
    boot['sqlite_path'] = str(db)
    config.write_text(json.dumps(boot))
    with closing(sqlite3.connect(db)) as sql, sql:
        assert sql.execute("SELECT driver,json_extract(config_json,'$.local_root') FROM strategies").fetchall() == [('local', str(original_uploads))]
        sql.execute("UPDATE strategies SET config_json=json_set(config_json,'$.local_root',?)", (str(copy / 'uploads'),))
    return db


def image_files(instance):
    return {file.relative_to(instance): file.read_bytes()
            for folder in ('uploads', 'thumbs') for file in (instance / folder).rglob('*') if file.is_file()}


def logical_state(db):
    with closing(sqlite3.connect(db.resolve().as_uri() + '?mode=ro', uri=True)) as sql:
        return tuple(sql.iterdump())


def rollback_read_probe(old, new, source, copy, relative_db, original_uploads, cookie, history, candidate):
    db = copy_sqlite_instance(source, copy, relative_db, original_uploads)
    with closing(sqlite3.connect(db)) as sql, sql:
        sql.execute("UPDATE settings SET v=json_set(v,'$.allow_guest_upload',json('true'),'$.captcha_on_guest_upload',json('false'),'$.guest_expire_days',0) WHERE k='system'")
    with running(new, copy) as addr:
        guest = upload(addr, '/api/app/upload', {}, 'public', png(bytes([0, 90, 0])))
    with closing(sqlite3.connect(db)) as sql, sql:
        assert sql.execute('UPDATE images SET created_at=1 WHERE user_id=0').rowcount == 1
        sql.execute("UPDATE settings SET v=json_set(v,'$.guest_expire_days',0,'$.tg_bot_enabled',json('false'),'$.tg_bot_token','') WHERE k='system'")

    # Control: v1.0.7 runs cleanup despite no incoming mutation requests.
    unsafe = copy.with_name('expiry-control')
    unsafe_db = copy_sqlite_instance(copy, unsafe, relative_db, copy / 'uploads')
    files_before = image_files(copy)
    with closing(sqlite3.connect(unsafe_db)) as sql, sql:
        sql.execute("UPDATE settings SET v=json_set(v,'$.guest_expire_days',1) WHERE k='system'")
    with running(old, unsafe):
        deadline = time.monotonic() + 5
        while time.monotonic() < deadline:
            with closing(sqlite3.connect(unsafe_db)) as sql:
                count = sql.execute('SELECT COUNT(*) FROM images WHERE user_id=0').fetchone()[0]
            if count == 0 and len(files_before.keys() - image_files(unsafe).keys()) == 2:
                break
            time.sleep(0.05)
        else:
            raise AssertionError('expiry-enabled control did not delete the database row, original and thumbnail')

    before = logical_state(db)
    boot_before = (copy / 'boot.json').read_bytes()
    with running(old, copy) as addr:
        check_files(addr, cookie, *history)
        check_files(addr, cookie, *candidate)
        deadline = time.monotonic() + 2
        while time.monotonic() < deadline:
            for path in guest[0]:
                request(addr, 'GET', path)
            time.sleep(0.05)
    assert logical_state(db) == before, 'rollback copy database changed during old-version read probes'
    assert (copy / 'boot.json').read_bytes() == boot_before
    assert image_files(copy) == files_before, 'rollback copy originals or thumbnails changed'
    assert not (copy / 'cache-purge.jsonl').exists()
    print('PASS: v1.0.7 startup expiry deleted an old guest row and both files in the enabled control; the isolated expiry-disabled copy retained them and its full logical state.')


def main(old, new):
    if not __debug__:
        raise RuntimeError('run without -O')
    os.umask(0o077)
    credentials = {'username': 'recovery', 'email': 'recovery@example.invalid', 'password': secrets.token_urlsafe(24)}
    login = {'login': credentials['username'], 'password': credentials['password']}
    with tempfile.TemporaryDirectory(prefix='img-lite-recovery-') as scratch:
        root = Path(scratch)
        live = root / 'instance'
        live.mkdir()
        with running(old, live) as addr:
            api(addr, '/api/app/setup', credentials)
            response, admin = api(addr, '/api/app/login', login)
            cookie = {'Cookie': response['Set-Cookie'].split(';', 1)[0]}
            admin_id = admin['user']['id']
            history = (
                upload(addr, '/api/app/upload', cookie, 'public', png(bytes([255, 0, 0]))),
                upload(addr, '/api/app/upload', cookie, 'private', png(bytes([0, 0, 255]))),
            )
        boot, database = sql_data(live)
        boot_bytes = (live / 'boot.json').read_bytes()
        with running(new, live) as addr:
            boot_api = api(addr, '/api/app/bootstrap', headers=cookie)[1]
            assert boot_api['user']['id'] == admin_id, 'boot signing state did not survive'
            check_files(addr, cookie, *history)
            target = api(addr, '/api/app/admin/users', {'username': 'target', 'email': 'target@example.invalid',
                         'password': secrets.token_urlsafe(16)}, cookie)[1]
            candidate = (
                upload(addr, '/api/app/upload', cookie, 'public', png(bytes([180, 80, 0]))),
                upload(addr, '/api/app/upload', cookie, 'private', png(bytes([0, 80, 180]))),
            )
        insert_offline_state(database, (admin_id, target['id']))
        with running(new, live) as addr:
            response, blob = request(addr, 'GET', '/api/app/admin/backup', headers=cookie)
            assert 'no-store' in response['Cache-Control']
            with zipfile.ZipFile(io.BytesIO(blob)) as archive:
                assert archive.testzip() is None
                assert 'boot.json' not in archive.namelist()
                assert not any(name.startswith(('uploads/', 'thumbs/')) for name in archive.namelist())
                metadata = json.loads(archive.read('metadata_snapshot.json'))
                assert metadata['image_count'] == len(metadata['images']) == 4
                snapshot = archive.read('img-lite.sqlite.db')
        saved = root / 'point'
        shutil.copytree(live, saved, ignore=shutil.ignore_patterns(database.name, database.name+'-wal', database.name+'-shm'))
        (saved / database.relative_to(live)).write_bytes(snapshot)
        expected = audit_state(saved / database.relative_to(live))
        assert expected == audit_state(database) and len(expected[2]) == 1
        live_files = image_files(live)
        rollback_read_probe(old, new, saved, root / 'rollback', database.relative_to(live), live / 'uploads', cookie, history, candidate)
        assert image_files(live) == live_files == image_files(saved)
        with running(new, live) as addr:
            assert (live / 'boot.json').read_bytes() == boot_bytes
            assert sql_data(live)[0] == boot and audit_state(database) == expected
            check_files(addr, cookie, *history)
            check_files(addr, cookie, *candidate)
            post = (
                upload(addr, '/api/app/upload', cookie, 'public', png(bytes([100, 100, 0]))),
                upload(addr, '/api/app/upload', cookie, 'private', png(bytes([0, 100, 100]))),
            )
        newer = root / 'newer-preserved'
        live.rename(newer)
        shutil.copytree(saved, live)
        with running(new, live) as addr:
            assert (live / 'boot.json').read_bytes() == boot_bytes
            assert audit_state(database) == expected
            check_files(addr, cookie, *history)
            check_files(addr, cookie, *candidate)
            request(addr, 'GET', post[0][0][0], expected=404)
        live.rename(root / 'restored-verified')
        newer.rename(live)
        with running(new, live) as addr:
            assert audit_state(database) == expected
            check_files(addr, cookie, *history)
            check_files(addr, cookie, *candidate)
            check_files(addr, cookie, *post)
        print('PASS: SQLite ZIP integrity and distinct recovery point; preserved boot, old and new links, access rules, settings, revisions, audit, and post-backup writes in the retained copy.')


if __name__ == '__main__':
    if len(sys.argv) != 3:
        sys.exit('usage: python3 tests/recovery108.py V107_BINARY CANDIDATE_BINARY')
    main(*sys.argv[1:])
