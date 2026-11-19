package service

import (
	"bufio"
	"errors"
	"io"
	"time"
)

// ErrAnthropicNativeStreamIdle indicates a read timeout. A streaming result
// may accompany this error so the handler can record usage already observed.
var ErrAnthropicNativeStreamIdle = errors.New("upstream stream data interval timeout")

type anthropicNativeScanResult struct {
	line string
	ok   bool
	err  error
}

// anthropicNativeLinePump applies a fresh timeout to each Scan call. The
// reader only advances on demand, so event processing or downstream writes
// are never charged against the next read interval.
type anthropicNativeLinePump struct {
	scanner  *bufio.Scanner
	body     io.ReadCloser
	interval time.Duration
	timer    *time.Timer
	read     chan struct{}
	results  chan anthropicNativeScanResult
	done     chan struct{}
	current  anthropicNativeScanResult
	finished bool
}

func newAnthropicNativeLinePump(scanner *bufio.Scanner, body io.ReadCloser, interval time.Duration) *anthropicNativeLinePump {
	p := &anthropicNativeLinePump{scanner: scanner, body: body, interval: interval}
	if interval <= 0 {
		return p
	}
	p.read = make(chan struct{}, 1)
	p.results = make(chan anthropicNativeScanResult, 1)
	p.done = make(chan struct{})
	go func() {
		for {
			select {
			case <-p.done:
				return
			case <-p.read:
				result := p.readLine()
				p.results <- result
				if !result.ok {
					return
				}
			}
		}
	}()
	return p
}

func (p *anthropicNativeLinePump) readLine() anthropicNativeScanResult {
	if p.scanner.Scan() {
		return anthropicNativeScanResult{line: p.scanner.Text(), ok: true}
	}
	return anthropicNativeScanResult{err: p.scanner.Err()}
}

func (p *anthropicNativeLinePump) Scan() bool {
	if p.finished {
		return false
	}
	if p.interval <= 0 {
		p.current = p.readLine()
		p.finished = !p.current.ok
		return p.current.ok
	}
	if p.timer == nil {
		p.timer = time.NewTimer(p.interval)
	} else {
		p.timer.Reset(p.interval)
	}
	p.read <- struct{}{}
	select {
	case p.current = <-p.results:
		p.timer.Stop()
	case <-p.timer.C:
		p.current = anthropicNativeScanResult{err: ErrAnthropicNativeStreamIdle}
		// Interrupt the pending Scan. Stopping the pump on its own cannot
		// interrupt a Read, and the detached request may otherwise live on.
		_ = p.body.Close()
	}
	p.finished = !p.current.ok
	return p.current.ok
}

func (p *anthropicNativeLinePump) Text() string { return p.current.line }
func (p *anthropicNativeLinePump) Err() error   { return p.current.err }

func (p *anthropicNativeLinePump) stop() {
	if p.done != nil {
		close(p.done)
	}
}

func (s *GatewayService) anthropicNativeStreamInterval() time.Duration {
	if s.cfg == nil || s.cfg.Gateway.StreamDataIntervalTimeout <= 0 {
		return 0
	}
	return time.Duration(s.cfg.Gateway.StreamDataIntervalTimeout) * time.Second
}
