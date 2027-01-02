package service

import (
	"bytes"
	"errors"
	"io"
	"math"
)

var errResponsesStreamOutputBufferFull = errors.New("responses stream pending output exceeds limit")

// responsesStreamWriteBuffer holds downstream bytes until the stream parser
// commits an event boundary. A bufio.Writer or net/http writer may send bytes
// as soon as a large line fills its buffer, even without an explicit Flush.
// Bound pending output by the upstream line limit plus space for framing and
// compatibility metadata, and release large allocations once committed.
type responsesStreamWriteBuffer struct {
	target io.Writer
	buf    bytes.Buffer
	limit  int
	err    error
}

const responsesStreamWriteSlack = 64 << 10

func newResponsesStreamWriteBuffer(target io.Writer, lineLimit int) *responsesStreamWriteBuffer {
	return &responsesStreamWriteBuffer{
		target: target,
		limit:  min(lineLimit, math.MaxInt-responsesStreamWriteSlack) + responsesStreamWriteSlack,
	}
}

func (b *responsesStreamWriteBuffer) reserve(n int) error {
	if b.err == nil && n > b.limit-b.buf.Len() {
		b.err = errResponsesStreamOutputBufferFull
	}
	return b.err
}

func (b *responsesStreamWriteBuffer) Write(p []byte) (int, error) {
	if err := b.reserve(len(p)); err != nil {
		return 0, err
	}
	return b.buf.Write(p)
}

func (b *responsesStreamWriteBuffer) WriteString(s string) (int, error) {
	if err := b.reserve(len(s)); err != nil {
		return 0, err
	}
	return b.buf.WriteString(s)
}

func (b *responsesStreamWriteBuffer) WriteByte(c byte) error {
	if err := b.reserve(1); err != nil {
		return err
	}
	return b.buf.WriteByte(c)
}

func (b *responsesStreamWriteBuffer) Buffered() int { return b.buf.Len() }

func (b *responsesStreamWriteBuffer) Reset() {
	b.err = nil
	if b.buf.Cap() > responsesStreamWriteSlack {
		b.buf = bytes.Buffer{}
	} else {
		b.buf.Reset()
	}
}

func (b *responsesStreamWriteBuffer) Truncate(n int) {
	if n <= 0 {
		b.Reset()
		return
	}
	if n < b.buf.Len() {
		b.buf.Truncate(n)
	}
	if b.buf.Len() <= b.limit {
		b.err = nil
	}
}

func (b *responsesStreamWriteBuffer) Flush() error {
	if b.err != nil {
		return b.err
	}
	_, err := b.buf.WriteTo(b.target)
	b.Reset()
	return err
}
