"""Black-box regression test: python3 tests/smoke.py OLD [NEW OLD ...]."""
import json
import os
import secrets
import socket
import struct
import subprocess
import sys
import tempfile
import time
import zlib
from contextlib import contextmanager
from http.client import HTTPConnection
from pathlib import Path
from urllib.parse import urlsplit


def png(color):
    def chunk(kind, body):
        return (struct.pack('>I', len(body)) + kind + body
                + struct.pack('>I', zlib.crc32(kind + body)))

    header = struct.pack('>IIBBBBB', 32, 32, 8, 2, 0, 0, 0)
    pixels = (b'\0' + color * 32) * 32
    return (b'\x89PNG\r\n\x1a\n' + chunk(b'IHDR', header)
            + chunk(b'IDAT', zlib.compress(pixels)) + chunk(b'IEND', b''))


@contextmanager
def running(binary, directory):
    with socket.socket() as sock:
        sock.bind(('127.0.0.1', 0))
        address = '127.0.0.1:%d' % sock.getsockname()[1]
    env = {key: os.environ[key] for key in ('PATH', 'LD_LIBRARY_PATH') if key in os.environ}
    env.update(DATA_DIR=directory, LISTEN_ADDR=address)
    with subprocess.Popen([str(Path(binary).resolve())], env=env) as proc:
        try:
            for _ in range(150):
                if proc.poll() is not None:
                    raise RuntimeError('application exited during startup')
                try:
                    request(address, 'GET', '/api/app/bootstrap')
                except ConnectionRefusedError:
                    time.sleep(0.1)
                else:
                    yield address
                    return
            raise TimeoutError('waiting for bootstrap')
        finally:
            proc.terminate()
            try:
                proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()


def request(address, method, path, body=None, headers=None, expected=200):
    conn = HTTPConnection(address, timeout=10)
    try:
        conn.request(method, path, body, headers or {})
        res = conn.getresponse()
        raw = res.read()
        if res.status != expected:
            raise AssertionError(f'{method} {path}: expected {expected}, got {res.status}')
        return res.headers, raw
    finally:
        conn.close()


def api(address, path, data=None, headers=None):
    if isinstance(data, dict):
        data = json.dumps(data).encode()
        headers = {**(headers or {}), 'Content-Type': 'application/json'}
    response, raw = request(address, 'POST' if data else 'GET', path, data, headers)
    result = json.loads(raw)
    assert result['status' if path.startswith('/api/v1/') else 'ok'] is True, path
    return response, result['data']


def upload(address, endpoint, auth, visibility, image):
    boundary = secrets.token_hex(16)
    parts = []
    for field, value in [('visibility', visibility.encode()), ('convert_webp', b'false'),
                         ('file', image)]:
        header = f'--{boundary}\r\nContent-Disposition: form-data; name="{field}"'
        if field == 'file':
            header += '; filename="example.png"\r\nContent-Type: image/png'
        parts.append(header.encode() + b'\r\n\r\n' + value + b'\r\n')
    parts.append(f'--{boundary}--\r\n'.encode())
    headers = dict(auth, **{'Content-Type': f'multipart/form-data; boundary={boundary}'})
    _, data = api(address, endpoint, b''.join(parts), headers)
    links = data['links']
    paths = []
    for key, prefix in [('url', '/i/'), ('thumbnail_url', '/t/')]:
        url = urlsplit(links[key])
        assert url.netloc == address and url.path.startswith(prefix), key
        paths.append(url.path)
    return paths, image


def check_files(address, auth, public, private):
    for ((original, thumbnail), image), headers in [(public, {}), (private, auth)]:
        for path in (original, thumbnail):
            if headers:
                request(address, 'GET', path, expected=403)
            response, data = request(address, 'GET', path, headers=headers)
            if headers:
                assert 'no-store' in response['Cache-Control']
            if path == original:
                assert data == image and response['Content-Type'] == 'image/png'
            else:
                assert data[:4] == b'RIFF' and data[8:12] == b'WEBP', 'install cwebp'


def main(binaries):
    if not binaries or not __debug__:
        sys.exit('Run without -O: python3 tests/smoke.py BINARY [NEXT ...]')
    credentials = {'username': 'tester', 'email': 'test@example.invalid',
                   'password': secrets.token_urlsafe(24)}
    login = {'login': credentials['username'], 'password': credentials['password']}
    with tempfile.TemporaryDirectory() as directory:
        uploads = []
        for index, binary in enumerate(binaries if len(binaries) > 1 else binaries * 2):
            with running(binary, directory) as address:
                assert b'id="app"' in request(address, 'GET', '/')[1]
                assert api(address, '/api/app/bootstrap')[1]['initialized'] == bool(index)
                if not index:
                    api(address, '/api/app/setup', credentials)
                request(address, 'GET', '/api/app/images', expected=401)
                request(address, 'GET', '/api/v1/profile', expected=401)
                response, _ = api(address, '/api/app/login', login)
                auth = {'Cookie': response['Set-Cookie'].split(';', 1)[0]}
                if not index:
                    token = api(address, '/api/v1/tokens', credentials)[1]['token']
                    assert token
                    bearer = {'Authorization': 'Bearer ' + token}
                api(address, '/api/v1/profile', headers=bearer)
                public = upload(address, '/api/v1/upload', bearer, 'public', png(bytes([255, index, 0])))
                private = upload(address, '/api/app/upload', auth, 'private', png(bytes([0, index, 255])))
                uploads.append((public, private))
                for pair in uploads:
                    check_files(address, auth, *pair)
                print(binary, 'PASS', 'reopen' if index else 'setup', '+ uploads; link pairs:', len(uploads))


if __name__ == '__main__':
    main(sys.argv[1:])
