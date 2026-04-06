package forwarder

import (
	"context"
	"io"
	"log/slog"
	"net"
	"sync"
	"time"
)

type Forwarder struct {
	listenAddr string
	targetAddr string
	listener   net.Listener
	mu         sync.Mutex
}

func New(listenAddr, targetAddr string) *Forwarder {
	return &Forwarder{
		listenAddr: listenAddr,
		targetAddr: targetAddr,
	}
}

func (f *Forwarder) ListenAddr() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listener != nil {
		return f.listener.Addr().String()
	}
	return f.listenAddr
}

func (f *Forwarder) Start(ctx context.Context) error {
	ln, err := net.Listen("tcp", f.listenAddr)
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.listener = ln
	f.mu.Unlock()

	slog.Debug("forwarder listening", "listen", ln.Addr().String(), "target", f.targetAddr)

	go func() {
		<-ctx.Done()
		ln.Close()
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-ctx.Done():
				return nil
			default:
				return err
			}
		}
		go f.handleConn(ctx, conn)
	}
}

func (f *Forwarder) handleConn(ctx context.Context, clientConn net.Conn) {
	targetConn, err := net.DialTimeout("tcp", f.targetAddr, 5*time.Second)
	if err != nil {
		slog.Error("failed to connect to target", "target", f.targetAddr, "error", err)
		clientConn.Close()
		return
	}

	var wg sync.WaitGroup
	wg.Add(2)

	// Client → Target
	go func() {
		defer wg.Done()
		io.Copy(targetConn, clientConn)
		if tc, ok := targetConn.(*net.TCPConn); ok {
			tc.CloseWrite()
		}
	}()

	// Target → Client
	go func() {
		defer wg.Done()
		io.Copy(clientConn, targetConn)
		if tc, ok := clientConn.(*net.TCPConn); ok {
			tc.CloseWrite()
		}
	}()

	wg.Wait()
	clientConn.Close()
	targetConn.Close()
}
