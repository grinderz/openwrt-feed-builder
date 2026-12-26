package feedbuilder

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
	"testing/synctest"
)

// A single in-memory connection lets synctest control time during Shutdown.
type pipeListener chan net.Conn

func (l pipeListener) Accept() (net.Conn, error) {
	conn, ok := <-l
	if !ok {
		return nil, net.ErrClosed
	}

	return conn, nil
}

func (l pipeListener) Close() error {
	close(l)
	return nil
}

func (l pipeListener) Addr() net.Addr { return &net.TCPAddr{} }

func cancelDuringDownload(t *testing.T) (net.Conn, <-chan error) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	client, server := net.Pipe()

	t.Cleanup(func() { closeQuietly(client) })

	listener := make(pipeListener, 1)
	listener <- server

	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "package")
	})

	done := make(chan error, 1)
	go func() { done <- serveHTTP(ctx, listener, handler) }()

	if _, err := io.WriteString(client, "GET / HTTP/1.1\r\nHost: feed\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}

	// net.Pipe cannot finish sending the response until the test reads it.
	synctest.Wait()
	cancel()
	synctest.Wait()

	return client, done
}

func TestServeDrainsDownload(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		client, done := cancelDuringDownload(t)

		select {
		case err := <-done:
			t.Fatalf("serve returned before the download finished: %v", err)
		default:
		}

		resp, err := http.ReadResponse(bufio.NewReader(client), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer closeQuietly(resp.Body)

		body, err := io.ReadAll(resp.Body)
		if err != nil || string(body) != "package" {
			t.Fatalf("response = %q, %v", body, err)
		}

		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestServeClosesStalledDownload(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		client, done := cancelDuringDownload(t)

		if err := <-done; !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("serve returned %v, want shutdown timeout", err)
		}

		if body, err := io.ReadAll(client); err != nil || len(body) != 0 {
			t.Fatalf("stalled connection was not closed: %q, %v", body, err)
		}
	})
}

func TestServeListenFailure(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	// An invalid port fails without opening a socket. A goroutine left
	// waiting for cancellation would keep the synctest bubble alive.
	synctest.Test(t, func(t *testing.T) {
		err := serve(context.WithoutCancel(t.Context()), dir, "127.0.0.1", -1)
		if _, ok := errors.AsType[*net.OpError](err); !ok {
			t.Fatalf("serve returned %v, want a listen error", err)
		}
	})
}
