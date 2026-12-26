package feedbuilder

// Serve the generated feed over HTTP for testing / small deployments.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"
)

const (
	serveHeaderTimeout   = 10 * time.Second
	serveShutdownTimeout = 5 * time.Second
)

func serve(ctx context.Context, directory, host string, port int) error {
	if _, err := os.Stat(directory); err != nil {
		return fmt.Errorf("%w does not exist yet: %s (run 'build' first)", errOutputDir, directory)
	}

	mux := http.NewServeMux()
	mux.Handle("/", http.FileServer(http.Dir(directory)))

	addr := net.JoinHostPort(host, strconv.Itoa(port))

	var config net.ListenConfig

	listener, err := config.Listen(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}

	shownHost := host
	if host == "0.0.0.0" || host == "::" {
		shownHost = "<this-host>"
	}

	fmt.Printf("Serving %s at http://%s:%d/  (Ctrl-C to stop)\n", directory, shownHost, port)

	if err := serveHTTP(ctx, listener, mux); err != nil {
		return fmt.Errorf("serve %s: %w", addr, err)
	}

	return nil
}

// Keep active downloads alive while the listener stops accepting requests.
// Serve returns as soon as Shutdown closes the listener, before the drain ends.
func serveHTTP(ctx context.Context, listener net.Listener, handler http.Handler) error {
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: serveHeaderTimeout}
	done := make(chan error, 1)

	go func() { done <- srv.Serve(listener) }()

	select {
	case err := <-done:
		return errors.Join(err, srv.Close())
	case <-ctx.Done():
	}

	shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), serveShutdownTimeout)
	defer cancel()

	err := srv.Shutdown(shutdown)
	if err != nil {
		err = errors.Join(err, srv.Close())
	}

	if serveErr := <-done; !errors.Is(serveErr, http.ErrServerClosed) {
		err = errors.Join(err, serveErr)
	}

	return err
}
