package engine

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestProgressDeadlineConnStopsWritingToSilentClient(t *testing.T) {
	server, client := net.Pipe()
	defer func() { _ = server.Close() }()
	defer func() { _ = client.Close() }()
	started := time.Now()
	_, err := (progressDeadlineConn{Conn: server, timeout: 50 * time.Millisecond}).Write(make([]byte, 1024*1024))
	if err == nil {
		t.Fatal("write to a silent client succeeded")
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("write to a silent client took %s", elapsed)
	}
}

func TestReadsDuringBlockedCommit(t *testing.T) {
	_, repo, home := fixture(t)
	s, err := load(home)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var committed Store
	if err := json.Unmarshal(b, &committed); err != nil {
		t.Fatal(err)
	}
	committed.home = s.home
	v := handle(&committed, Request{Version: 2, Op: "attach", Path: repo})
	if v.Outcome != "ok" {
		t.Fatal(v)
	}
	committed.Runs[v.RunID].Intent = strings.Repeat("x", 17*1024*1024)
	v = handle(s, Request{Version: 2, Op: "attach", Path: repo})
	if v.Outcome != "ok" {
		t.Fatal(v)
	}
	connections := make(chan net.Conn)
	release := make(chan struct{})
	started := make(chan struct{})
	finished := make(chan error, 1)
	pending := make(chan net.Conn, 1)
	var releaseOnce sync.Once
	finishedSeen := false
	go func() {
		finished <- commitWhileServing(func() (*Store, error) { return &committed, nil }, connections, pending, func() error { close(started); <-release; return nil })
	}()
	t.Cleanup(func() {
		releaseOnce.Do(func() { close(release) })
		if !finishedSeen {
			if err := <-finished; err != nil {
				t.Error(err)
			}
		}
	})
	<-started
	queuedServer, queuedClient := net.Pipe()
	defer func() { _ = queuedClient.Close() }()
	pending <- queuedServer
	slowServer, slowClient := net.Pipe()
	defer func() { _ = slowClient.Close() }()
	connections <- slowServer
	if _, err := io.WriteString(slowClient, `{"version":2,`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if _, err := io.WriteString(slowClient, `"op":"inspect","path":"`+repo+`"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	if err := slowClient.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	var slowResponse [1]byte
	if _, err := slowClient.Read(slowResponse[:]); err != nil || slowResponse[0] != '{' {
		t.Fatalf("slow client did not receive its answer: response=%q error=%v", slowResponse, err)
	}
	for _, op := range []string{"inspect", "watch", "models"} {
		t.Run(op, func(t *testing.T) {
			server, client := net.Pipe()
			defer func() { _ = client.Close() }()
			connections <- server
			go func() {
				_ = json.NewEncoder(client).Encode(Request{Version: 2, Op: op, Path: repo})
			}()
			if err := client.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			if op == "inspect" {
				var first [1]byte
				if _, err := client.Read(first[:]); err != nil || first[0] != '{' {
					t.Fatalf("second inspect did not start promptly: %q, %v", first, err)
				}
				if _, err := io.Copy(io.Discard, client); err != nil {
					t.Fatal(err)
				}
				return
			}
			if err := client.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
				t.Fatal(err)
			}
			var got Response
			if err := json.NewDecoder(client).Decode(&got); err == nil {
				t.Fatalf("%s was refused while the pending queue was full: %+v", op, got)
			}
		})
	}
	_ = (<-pending).Close()
	releaseOnce.Do(func() { close(release) })
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	finishedSeen = true
	gotOps := map[string]bool{}
	for range 2 {
		select {
		case queued := <-pending:
			var got Request
			if err := json.NewDecoder(queued).Decode(&got); err != nil {
				t.Fatal(err)
			}
			gotOps[got.Op] = true
			_ = queued.Close()
		case <-time.After(time.Second):
			t.Fatal("queued reads did not wait outside the full pending queue")
		}
	}
	if !gotOps["watch"] || !gotOps["models"] {
		t.Fatalf("full queue lost a read: %v", gotOps)
	}
}

func TestRequestsDuringFailedCommitReceiveError(t *testing.T) {
	connections := make(chan net.Conn)
	pending := make(chan net.Conn, 1)
	release := make(chan struct{})
	started := make(chan struct{})
	finished := make(chan error, 1)
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	go func() {
		finished <- commitWhileServing(nil, connections, pending, func() error {
			close(started)
			<-release
			return errors.New("disk full")
		})
	}()
	<-started

	server, client := net.Pipe()
	defer func() { _ = client.Close() }()
	connections <- server
	if err := json.NewEncoder(client).Encode(Request{Version: 2, Op: "models"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for len(pending) == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if len(pending) == 0 {
		t.Fatal("request was not queued during the blocked commit")
	}
	if err := client.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	responseDone := make(chan struct {
		response Response
		err      error
	}, 1)
	go func() {
		var response Response
		err := json.NewDecoder(client).Decode(&response)
		responseDone <- struct {
			response Response
			err      error
		}{response, err}
	}()
	releaseOnce.Do(func() { close(release) })
	if err := <-finished; err == nil || err.Error() != "disk full" {
		t.Fatalf("save error = %v; want disk full", err)
	}
	got := <-responseDone
	if got.err != nil || got.response.Error != "storage commit failed: disk full" {
		t.Fatalf("queued request did not receive the save failure: response=%+v error=%v", got.response, got.err)
	}
}

func TestReadCompletingAfterCommit(t *testing.T) {
	_, repo, home := fixture(t)
	committed, err := load(home)
	if err != nil {
		t.Fatal(err)
	}
	connections := make(chan net.Conn)
	pending := make(chan net.Conn, 64)
	release := make(chan struct{})
	started := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		finished <- commitWhileServing(func() (*Store, error) { return committed, nil }, connections, pending, func() error {
			close(started)
			<-release
			return nil
		})
	}()
	<-started

	server, client := net.Pipe()
	defer func() { _ = client.Close() }()
	connections <- server
	if _, err := io.WriteString(client, `{"version":2,`); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(client, `"op":"inspect","path":"`+repo+`"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	if err := client.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	select {
	case queued := <-pending:
		var request Request
		if err := json.NewDecoder(queued).Decode(&request); err != nil {
			t.Fatal(err)
		}
		go reply(queued, request, handle(committed, request))
	case <-time.After(5 * time.Second):
		t.Fatal("request completing after the commit was not queued")
	}
	var response Response
	if err := json.NewDecoder(client).Decode(&response); err != nil || response.Outcome != "ok" {
		t.Fatalf("client completing after commit did not receive its answer: response=%+v error=%v", response, err)
	}
}
