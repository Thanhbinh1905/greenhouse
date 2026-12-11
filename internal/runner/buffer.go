package runner

import "bytes"

type Buffer struct {
	bytes.Buffer
	limit    int
	exceeded bool
	tail     []byte
}

func (b *Buffer) Write(p []byte) (int, error) {
	n := len(p)
	if b.exceeded || b.Len()+n > b.limit {
		b.exceeded = true
		b.tail = append(b.tail, p...)
		if len(b.tail) > b.limit {
			b.tail = b.tail[len(b.tail)-b.limit:]
		}
		return n, nil
	}
	return b.Buffer.Write(p)
}

func NewBuffer(limit int) *Buffer { return &Buffer{limit: limit} }
func (b *Buffer) Exceeded() bool  { return b.exceeded }
func (b *Buffer) Tail() []byte    { return b.tail }
