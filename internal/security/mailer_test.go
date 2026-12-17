package security

import (
	"errors"
	"net"
	"net/textproto"
	"testing"
	"time"

	"img-lite/internal/model"
)

func TestSMTPIPv6Address(t *testing.T) {
	ln, err := net.ListenTCP("tcp6", &net.TCPAddr{IP: net.IPv6loopback})
	if err != nil {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	defer ln.Close()
	for _, host := range []string{"::1", "[::1]"} {
		t.Run(host, func(t *testing.T) {
			if err := ln.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				conn, err := ln.Accept()
				if err == nil {
					defer conn.Close()
					_, err = conn.Write([]byte("421 test greeting\r\n"))
				}
				done <- err
			}()
			cfg := model.SystemSettings{SMTPHost: host, SMTPPort: ln.Addr().(*net.TCPAddr).Port, SMTPFrom: "test@example.invalid"}
			err := SendSMTPMail(cfg, "recipient@example.invalid", "test", "")
			var greeting *textproto.Error
			if serverErr := <-done; serverErr != nil || !errors.As(err, &greeting) || greeting.Code != 421 || greeting.Msg != "test greeting" {
				t.Fatalf("SMTP greeting not received: client=%v, server=%v", err, serverErr)
			}
		})
	}
}
