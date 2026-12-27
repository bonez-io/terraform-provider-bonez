// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

package client

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestNotSentError(t *testing.T) {
	create := func(t *testing.T, origin string, transport http.RoundTripper) error {
		t.Helper()
		c, err := New(origin, "token")
		if err != nil {
			t.Fatal(err)
		}
		c.http.Transport = transport
		c.http.Timeout = 300 * time.Millisecond
		_, err = (&BoundClient{client: c, OrganizationID: "ws-123"}).Create(context.Background(), "review", Spec{})
		if err == nil {
			t.Fatal("expected an error")
		}
		return err
	}
	var unsent *NotSentError

	t.Run("TLS handshake timeout", func(t *testing.T) {
		// The kernel accepts the connection, but nothing answers the handshake.
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		for name, transport := range map[string]*http.Transport{
			"client timeout": {}, "transport timeout": {TLSHandshakeTimeout: 50 * time.Millisecond},
		} {
			if err := create(t, "https://"+l.Addr().String(), transport); !errors.As(err, &unsent) {
				t.Errorf("%s: %v, want NotSentError", name, err)
			}
		}
	})

	t.Run("connection refused", func(t *testing.T) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		l.Close()
		if err := create(t, "http://"+l.Addr().String(), &http.Transport{}); !errors.As(err, &unsent) {
			t.Fatalf("%v, want NotSentError", err)
		}
	})

	t.Run("response timeout after the request was sent", func(t *testing.T) {
		received, release := make(chan struct{}, 1), make(chan struct{})
		s := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			received <- struct{}{}
			<-release
		}))
		defer s.Close()
		defer close(release)
		if err := create(t, s.URL, s.Client().Transport); errors.As(err, &unsent) {
			t.Fatalf("%v, want an uncertain outcome", err)
		}
		<-received
	})

	// GOAWAY names the last stream the server processed. RST_STREAM ends stream 1, the request, with an error code.
	goAway := func(lastStream byte) []byte {
		return []byte{0, 0, 8, 7, 0, 0, 0, 0, 0, 0, 0, 0, lastStream, 0, 0, 0, 0}
	}
	reset := func(code byte) []byte { return append(goAway(1), 0, 0, 4, 3, 0, 0, 0, 0, 1, 0, 0, 0, code) }
	// Newer Go versions no longer retry PROTOCOL_ERROR, so its outcome is a plain lost response there.
	for name, reply := range map[string][]byte{
		"PROTOCOL_ERROR": reset(1), "REFUSED_STREAM": reset(7), "GOAWAY for an unprocessed stream": goAway(0),
	} {
		t.Run("HTTP/2 "+name+" after the request was received, then redial fails", func(t *testing.T) {
			certs := httptest.NewTLSServer(nil)
			defer certs.Close()
			l, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: certs.TLS.Certificates, NextProtos: []string{"h2"}})
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			served := make(chan error, 1)
			go func() { served <- refuseHTTP2Request(l, reply) }()
			dials := 0
			transport := &http.Transport{
				ForceAttemptHTTP2: true,
				TLSClientConfig:   certs.Client().Transport.(*http.Transport).TLSClientConfig.Clone(),
				DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
					if dials++; dials > 1 {
						return nil, errors.New("connection refused")
					}
					return (&net.Dialer{}).DialContext(ctx, network, addr)
				},
			}
			err = create(t, "https://"+l.Addr().String(), transport)
			transport.CloseIdleConnections()
			l.Close()
			if serveErr := <-served; serveErr != nil {
				t.Fatal(serveErr)
			}
			if errors.As(err, &unsent) {
				t.Fatalf("%v, want an uncertain outcome", err)
			}
			if name != "PROTOCOL_ERROR" && dials != 2 {
				t.Fatalf("dials = %d, want a failed redial", dials)
			}
			var hidden *HiddenAttemptError
			if errors.As(err, &hidden) != (dials == 2) {
				t.Fatalf("%v after %d dials, want HiddenAttemptError only after a redial", err, dials)
			}
		})
	}

	// A pooled connection breaks on the next write, and the server can no longer be dialed.
	for name, tc := range map[string]struct {
		written int
		unsent  bool
	}{
		"pooled connection fails before writing, then redial fails": {0, true},
		"pooled connection fails after a partial write":             {1, false},
	} {
		t.Run(name, func(t *testing.T) {
			var puts atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPut {
					puts.Add(1)
				}
			}))
			defer s.Close()
			var pooled *brokenConn
			dials := 0
			transport := &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				if dials++; dials > 1 {
					return nil, errors.New("connection refused")
				}
				conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
				pooled = &brokenConn{Conn: conn, written: tc.written}
				return pooled, err
			}}
			defer transport.CloseIdleConnections()
			res, err := (&http.Client{Transport: transport}).Get(s.URL)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.Copy(io.Discard, res.Body); err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			pooled.broken.Store(true)
			err = create(t, s.URL, transport)
			if errors.As(err, &unsent) != tc.unsent {
				t.Fatalf("%v, want NotSentError = %t", err, tc.unsent)
			}
			wantDials := 1
			if tc.unsent {
				wantDials = 2
			}
			if dials != wantDials || puts.Load() != 0 {
				t.Fatalf("dials = %d, PUTs = %d; want %d dials and no PUT", dials, puts.Load(), wantDials)
			}
		})
	}
}

// brokenConn accepts only the first written bytes of a write once broken is set.
type brokenConn struct {
	net.Conn
	written int
	broken  atomic.Bool
}

func (c *brokenConn) Write(p []byte) (int, error) {
	if !c.broken.Load() {
		return c.Conn.Write(p)
	}
	n, _ := c.Conn.Write(p[:c.written])
	return n, errors.New("broken pipe")
}

// refuseHTTP2Request reads one whole request, then answers with the raw frames in reply.
func refuseHTTP2Request(l net.Listener, reply []byte) error {
	conn, err := l.Accept()
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	if _, err := io.ReadFull(conn, make([]byte, len("PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"))); err != nil {
		return err
	}
	const data, settings, endStream = 0, 4, 1
	if _, err := conn.Write([]byte{0, 0, 0, settings, 0, 0, 0, 0, 0}); err != nil {
		return err
	}
	for {
		var header [9]byte // length (3), type, flags, stream (4)
		if _, err := io.ReadFull(conn, header[:]); err != nil {
			return err
		}
		length := int64(header[0])<<16 | int64(header[1])<<8 | int64(header[2])
		if _, err := io.CopyN(io.Discard, conn, length); err != nil {
			return err
		}
		if header[3] == data && header[4]&endStream != 0 {
			break
		}
	}
	if _, err := conn.Write(reply); err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, conn) // until the client closes the connection
	return nil
}
