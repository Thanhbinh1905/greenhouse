package engine

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"sync"
	"time"
)

const requestReadTimeout = 5 * time.Second

func decodeRequest(c net.Conn) (Request, error) {
	var q Request
	if err := c.SetReadDeadline(time.Now().Add(requestReadTimeout)); err != nil {
		return q, err
	}
	dec := json.NewDecoder(io.LimitReader(c, 65536))
	dec.DisallowUnknownFields()
	err := dec.Decode(&q)
	return q, err
}

func requestReadError(err error) string {
	if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
		return "request timed out; run `greenhouse axi inspect` to check state"
	}
	return "invalid request: " + err.Error()
}

type progressDeadlineConn struct {
	net.Conn
	timeout time.Duration
}

func (c progressDeadlineConn) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		n := min(len(p), 16*1024)
		if err := c.SetWriteDeadline(time.Now().Add(c.timeout)); err != nil {
			return written, err
		}
		count, err := c.Conn.Write(p[:n])
		written += count
		p = p[count:]
		if err != nil {
			return written, err
		}
		if count == 0 {
			return written, io.ErrShortWrite
		}
	}
	return written, nil
}

func reply(c net.Conn, q Request, v Response) {
	stamp(&v, q.Version)
	defer func() { _ = c.Close() }()
	_ = json.NewEncoder(progressDeadlineConn{Conn: c, timeout: 5 * time.Second}).Encode(v)
}

func replyAsync(c net.Conn, q Request, v Response, slots chan struct{}, workers *sync.WaitGroup) {
	select {
	case slots <- struct{}{}:
		workers.Add(1)
		go func() {
			defer workers.Done()
			defer func() { <-slots }()
			reply(c, q, v)
		}()
	default:
		_ = c.Close()
	}
}

func commitWhileServing(readSnapshot func() (*Store, error), connections <-chan net.Conn, pending chan net.Conn, save func() error) error {
	var snapshot *Store
	done := make(chan error, 1)
	stopped := make(chan struct{})
	var stopOnce sync.Once
	stop := func() { stopOnce.Do(func() { close(stopped) }) }
	defer stop()
	var stopErr error
	var workers sync.WaitGroup
	decoders := make(chan struct{}, 64)
	waiting := make(chan struct{}, 64)
	replies := make(chan struct{}, 64)
	decoded := make(chan struct {
		conn    net.Conn
		request Request
		err     error
		arrived time.Time
	})
	go func() { done <- save() }()
	for {
		select {
		case err := <-done:
			if err == nil {
				return nil
			}
			stopErr = err
			stop()
			for len(pending) > 0 {
				conn := <-pending
				if queued, ok := conn.(*queuedConnection); ok {
					workers.Add(1)
					go func() {
						defer workers.Done()
						reply(queued.Conn, queued.request, Response{Outcome: "error", Error: "storage commit failed: " + err.Error()})
					}()
				} else {
					_ = conn.Close()
				}
			}
			workers.Wait()
			return err
		case c, ok := <-connections:
			if !ok {
				connections = nil
				continue
			}
			select {
			case decoders <- struct{}{}:
			default:
				replyAsync(c, Request{}, Response{Outcome: "refused", Error: "storage commit is busy; retry the same `greenhouse axi` command"}, replies, &workers)
				continue
			}
			workers.Add(1)
			go func() {
				defer workers.Done()
				defer func() { <-decoders }()
				arrived := time.Now()
				q, err := decodeRequest(c)
				select {
				case decoded <- struct {
					conn    net.Conn
					request Request
					err     error
					arrived time.Time
				}{c, q, err, arrived}:
				case <-stopped:
					if stopErr != nil {
						reply(c, q, Response{Outcome: "error", Error: "storage commit failed: " + stopErr.Error()})
						return
					}
					if err != nil {
						reply(c, q, Response{Outcome: "refused", Error: requestReadError(err)})
						return
					}
					queueAfterCommit(c, q, arrived, pending)
				}
			}()
		case request := <-decoded:
			c, q, err, arrived := request.conn, request.request, request.err, request.arrived
			if err != nil {
				replyAsync(c, q, Response{Outcome: "refused", Error: requestReadError(err)}, replies, &workers)
			} else if q.Op == "inspect" || q.Op == "transcript" {
				if snapshot == nil {
					snapshot, err = readSnapshot()
					if err != nil {
						replyAsync(c, q, Response{Outcome: "error", Error: "load committed state: " + err.Error()}, replies, &workers)
						continue
					}
				}
				v := handle(snapshot, q)
				go reply(c, q, v)
			} else if len(pending) == cap(pending) && q.Op != "watch" && q.Op != "models" && q.Op != "logs" {
				replyAsync(c, q, Response{Outcome: "refused", Error: "storage commit queue is full; retry the same request and action_id"}, replies, &workers)
			} else {
				if len(pending) == cap(pending) {
					select {
					case waiting <- struct{}{}:
						workers.Add(1)
						go func() {
							defer workers.Done()
							defer func() { <-waiting }()
							<-stopped
							if stopErr != nil {
								reply(c, q, Response{Outcome: "error", Error: "storage commit failed: " + stopErr.Error()})
								return
							}
							queueAfterCommit(c, q, arrived, pending)
						}()
					default:
						replyAsync(c, q, Response{Outcome: "refused", Error: "storage commit queue is full; retry the same `greenhouse axi` command"}, replies, &workers)
					}
				} else {
					data, _ := json.Marshal(q)
					pending <- &queuedConnection{Conn: c, input: io.MultiReader(bytes.NewReader(append(data, '\n')), c), arrived: arrived, request: q}
				}
			}
		}
	}
}

func queueAfterCommit(c net.Conn, q Request, arrived time.Time, pending chan net.Conn) {
	data, _ := json.Marshal(q)
	queued := &queuedConnection{Conn: c, input: io.MultiReader(bytes.NewReader(append(data, '\n')), c), arrived: arrived, request: q}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case pending <- queued:
	case <-timer.C:
		reply(c, q, Response{Outcome: "error", Error: "request was not processed; run `greenhouse axi inspect` to check state"})
	}
}

type queuedConnection struct {
	net.Conn
	input   io.Reader
	arrived time.Time
	request Request
}

func (c *queuedConnection) Read(p []byte) (int, error) { return c.input.Read(p) }
