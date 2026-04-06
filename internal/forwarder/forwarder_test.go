package forwarder

import (
	"context"
	"fmt"
	"io"
	"net"
	"testing"
	"time"
)

func startEchoServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				io.Copy(conn, conn)
				conn.Close()
			}()
		}
	}()

	return ln.Addr().String()
}

func TestForwardBidirectional(t *testing.T) {
	echoAddr := startEchoServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	f := New("127.0.0.1:0", echoAddr)
	go f.Start(ctx)
	time.Sleep(50 * time.Millisecond)

	conn, err := net.Dial("tcp", f.ListenAddr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	msg := "hello devproxy"
	conn.Write([]byte(msg))
	conn.(*net.TCPConn).CloseWrite()

	buf, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	if string(buf) != msg {
		t.Errorf("expected %q, got %q", msg, string(buf))
	}
}

func TestForwardShutdown(t *testing.T) {
	echoAddr := startEchoServer(t)
	ctx, cancel := context.WithCancel(context.Background())

	f := New("127.0.0.1:0", echoAddr)
	go f.Start(ctx)
	time.Sleep(50 * time.Millisecond)

	cancel()
	time.Sleep(50 * time.Millisecond)

	_, err := net.DialTimeout("tcp", f.ListenAddr(), 100*time.Millisecond)
	if err == nil {
		t.Error("expected connection refused after shutdown")
	}
}

func TestForwardMultipleConnections(t *testing.T) {
	echoAddr := startEchoServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	f := New("127.0.0.1:0", echoAddr)
	go f.Start(ctx)
	time.Sleep(50 * time.Millisecond)

	for i := 0; i < 5; i++ {
		conn, err := net.Dial("tcp", f.ListenAddr())
		if err != nil {
			t.Fatal(err)
		}
		msg := fmt.Sprintf("msg-%d", i)
		conn.Write([]byte(msg))
		conn.(*net.TCPConn).CloseWrite()
		buf, _ := io.ReadAll(conn)
		conn.Close()
		if string(buf) != msg {
			t.Errorf("connection %d: expected %q, got %q", i, msg, string(buf))
		}
	}
}
