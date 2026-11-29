package storage

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/lyrarma/cloud-api/src/models"
)

// commitFaultProxy drops PostgreSQL's COMMIT acknowledgement after the server commits.
// This verifies an ambiguous real transaction, rather than simulating a rollback with mocks.
type commitFaultProxy struct {
	listener    net.Listener
	target      string
	armed       atomic.Bool
	injected    atomic.Bool
	connections sync.Map
	workers     sync.WaitGroup
	cancel      context.CancelFunc
}

func newCommitFaultProxy(t *testing.T, target string) *commitFaultProxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := &commitFaultProxy{listener: listener, target: target, cancel: cancel}
	p.workers.Add(1)
	go func() {
		defer p.workers.Done()
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			p.connections.Store(client, struct{}{})
			p.workers.Add(1)
			go func() {
				defer p.workers.Done()
				defer p.connections.Delete(client)
				defer client.Close()
				p.forward(ctx, client)
			}()
		}
	}()
	t.Cleanup(func() {
		cancel()
		listener.Close()
		p.connections.Range(func(key, value any) bool { key.(net.Conn).Close(); return true })
		p.workers.Wait()
	})
	return p
}

func readPGFrame(reader io.Reader) (byte, []byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return 0, nil, err
	}
	size := binary.BigEndian.Uint32(header[1:])
	if size < 4 || size > 16<<20 {
		return 0, nil, errors.New("invalid PostgreSQL test frame")
	}
	frame := make([]byte, 1+int(size))
	copy(frame, header[:])
	_, err := io.ReadFull(reader, frame[5:])
	return header[0], frame, err
}

func (p *commitFaultProxy) forward(ctx context.Context, client net.Conn) {
	backend, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", p.target)
	if err != nil {
		return
	}
	defer backend.Close()
	// These tests explicitly disable TLS so PostgreSQL frames remain inspectable.
	var length [4]byte
	if _, err := io.ReadFull(client, length[:]); err != nil {
		return
	}
	size := binary.BigEndian.Uint32(length[:])
	if size < 8 || size > 1<<20 {
		return
	}
	startup := make([]byte, int(size))
	copy(startup, length[:])
	if _, err := io.ReadFull(client, startup[4:]); err != nil {
		return
	}
	if _, err := backend.Write(startup); err != nil {
		return
	}
	backendDone := make(chan struct{})
	go func() {
		defer close(backendDone)
		defer client.Close()
		defer backend.Close()
		for {
			kind, frame, err := readPGFrame(backend)
			if err != nil {
				return
			}
			if kind == 'C' && string(frame[5:]) == "COMMIT\x00" && p.armed.CompareAndSwap(true, false) {
				p.injected.Store(true)
				return
			}
			if _, err := client.Write(frame); err != nil {
				return
			}
		}
	}()
	for {
		_, frame, err := readPGFrame(client)
		if err != nil {
			break
		}
		if _, err := backend.Write(frame); err != nil {
			break
		}
	}
	backend.Close()
	client.Close()
	<-backendDone
}

func TestPostgresLostCommitAcknowledgement(t *testing.T) {
	store := uploadTestStore(t, false)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := store.EnsureUserProfile(models.UserProfile{ID: "owner", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	u := testSession(t, "owner", 10)
	if err := store.CreateUpload(ctx, u, 100, 32); err != nil {
		t.Fatal(err)
	}
	if err := store.SetUploadReady(ctx, u, "s3-upload"); err != nil {
		t.Fatal(err)
	}
	if err := store.BeginUploadCompletion(ctx, u, nil); err != nil {
		t.Fatal(err)
	}
	cfg := store.db.Config()
	if cfg.ConnConfig.TLSConfig != nil {
		t.Skip("commit fault injection requires a disposable PostgreSQL connection with sslmode=disable")
	}
	if net.ParseIP(cfg.ConnConfig.Host) == nil && cfg.ConnConfig.Host != "localhost" {
		t.Skip("commit fault injection requires a local disposable TCP PostgreSQL server")
	}
	proxy := newCommitFaultProxy(t, net.JoinHostPort(cfg.ConnConfig.Host, strconv.Itoa(int(cfg.ConnConfig.Port))))
	cfg.ConnConfig.Host = "127.0.0.1"
	cfg.ConnConfig.Port = uint16(proxy.listener.Addr().(*net.TCPAddr).Port)
	cfg.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	faultStore := &SQLStore{db: pool}
	proxy.armed.Store(true)
	if _, err := faultStore.CommitUpload(ctx, u, 10); err == nil {
		t.Fatal("lost acknowledgement did not reach caller")
	}
	if !proxy.injected.Load() {
		t.Fatal("COMMIT response was not intercepted")
	}
	durable, err := store.GetUpload(ctx, "owner", u.ID)
	if err != nil || durable.Status != models.UploadCompleted {
		t.Fatal("real transaction did not commit before response loss", err)
	}
	if _, err := store.GetFile(ctx, "owner", u.FileID); err != nil {
		t.Fatal("committed file metadata missing", err)
	}
	if _, err := faultStore.CommitUpload(ctx, u, 10); err != nil {
		t.Fatal("ambiguous transaction retry failed", err)
	}
	used, reserved, err := store.StorageUsage(ctx, "owner")
	if err != nil || used != 10 || reserved != 0 {
		t.Fatal("retry charged quota twice", used, reserved, err)
	}
}
