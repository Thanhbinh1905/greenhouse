package engine

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"time"
)

func decodeRequest(c net.Conn) (Request, error) {
	var q Request
	if err := c.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return q, err
	}
	dec := json.NewDecoder(io.LimitReader(c, 65536))
	dec.DisallowUnknownFields()
	err := dec.Decode(&q)
	return q, err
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

func commitWhileServing(readSnapshot func() (*Store, error), connections <-chan net.Conn, pending chan<- net.Conn, save func() error) error {
	var snapshot *Store
	done := make(chan error, 1)
	stopped := make(chan struct{})
	defer close(stopped)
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
			return err
		case c, ok := <-connections:
			if !ok {
				connections = nil
				continue
			}
			go func() {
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
					_ = c.Close()
				}
			}()
		case request := <-decoded:
			c, q, err, arrived := request.conn, request.request, request.err, request.arrived
			if err != nil {
				reply(c, q, Response{Outcome: "refused", Error: "invalid request: " + err.Error()})
			} else if q.Op == "inspect" || q.Op == "transcript" {
				if snapshot == nil {
					snapshot, err = readSnapshot()
					if err != nil {
						reply(c, q, Response{Outcome: "error", Error: "load committed state: " + err.Error()})
						continue
					}
				}
				v := handle(snapshot, q)
				go reply(c, q, v)
			} else if len(pending) == cap(pending) && q.Op != "watch" && q.Op != "models" && q.Op != "logs" {
				reply(c, q, Response{Outcome: "refused", Error: "storage commit queue is full; retry the same request and action_id"})
			} else {
				data, _ := json.Marshal(q)
				queued := &queuedConnection{Conn: c, input: io.MultiReader(bytes.NewReader(append(data, '\n')), c), arrived: arrived}
				if len(pending) == cap(pending) {
					go func() { pending <- queued }()
				} else {
					pending <- queued
				}
			}
		}
	}
}

type queuedConnection struct {
	net.Conn
	input   io.Reader
	arrived time.Time
}

func (c *queuedConnection) Read(p []byte) (int, error) { return c.input.Read(p) }
