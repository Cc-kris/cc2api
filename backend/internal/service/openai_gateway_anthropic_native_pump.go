package service

import (
	"bufio"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

// ErrAnthropicNativeStreamIdle indicates a read timeout. A streaming result
// may accompany this error so the handler can record usage already observed.
var ErrAnthropicNativeStreamIdle = errors.New("upstream stream data interval timeout")

var errAnthropicNativeClientGone = errors.New("client gone")

type anthropicNativeScanResult struct {
	line        string
	budgetBytes int
	ok          bool
	err         error
}

// anthropicNativeLinePump applies a fresh timeout to each Scan call. The
// reader only advances on demand, so event processing or downstream writes
// are never charged against the next read interval.
type anthropicNativeLinePump struct {
	scanner     *bufio.Scanner
	body        io.ReadCloser
	interval    time.Duration
	timer       *time.Timer
	read        chan struct{}
	results     chan anthropicNativeScanResult
	done        chan struct{}
	exited      chan struct{}
	stopOnce    sync.Once
	queueBudget *sseQueueBudget
	current     anthropicNativeScanResult
	finished    bool
	pending     bool
}

func newAnthropicNativeLinePump(scanner *bufio.Scanner, body io.ReadCloser, interval time.Duration, configs ...*config.Config) *anthropicNativeLinePump {
	var cfg *config.Config
	if len(configs) > 0 {
		cfg = configs[0]
	}
	p := &anthropicNativeLinePump{
		scanner:     scanner,
		body:        body,
		interval:    interval,
		queueBudget: newSSEQueueBudget(cfg),
	}
	return p
}

func (p *anthropicNativeLinePump) start() {
	p.read = make(chan struct{}, 1)
	p.results = make(chan anthropicNativeScanResult, 1)
	p.done = make(chan struct{})
	p.exited = make(chan struct{})
	go func() {
		defer close(p.exited)
		for {
			select {
			case <-p.done:
				return
			case <-p.read:
				result := p.readLine()
				if result.ok && len(result.line) > 0 && p.queueBudget != nil {
					budgetBytes := len(result.line)
					if !p.queueBudget.acquire(budgetBytes, p.done) {
						return
					}
					result.budgetBytes = budgetBytes
				}
				select {
				case p.results <- result:
				case <-p.done:
					if result.budgetBytes > 0 && p.queueBudget != nil {
						p.queueBudget.release(result.budgetBytes)
					}
					return
				}
				if !result.ok {
					return
				}
			}
		}
	}()
}

func (p *anthropicNativeLinePump) readLine() anthropicNativeScanResult {
	if p.scanner.Scan() {
		return anthropicNativeScanResult{line: p.scanner.Text(), ok: true}
	}
	return anthropicNativeScanResult{err: p.scanner.Err()}
}

func (p *anthropicNativeLinePump) Scan() bool {
	_, _ = p.nextOrClientGone(nil)
	return p.current.ok
}

// nextOrClientGone leaves an in-flight read intact on client cancellation so
// the caller can keep draining the same response for its final billing usage.
func (p *anthropicNativeLinePump) nextOrClientGone(clientGone <-chan struct{}) (string, error) {
	if !p.finished {
		if p.interval <= 0 && clientGone == nil && p.done == nil {
			p.current = p.readLine()
		} else {
			if p.done == nil {
				p.start()
			}
			if !p.pending {
				p.pending = true
				p.read <- struct{}{}
			}
			var timeout <-chan time.Time
			if p.interval > 0 {
				if p.timer == nil {
					p.timer = time.NewTimer(p.interval)
				} else {
					p.timer.Reset(p.interval)
				}
				defer p.timer.Stop()
				timeout = p.timer.C
			}
			select {
			case p.current = <-p.results:
				if p.current.budgetBytes > 0 && p.queueBudget != nil {
					p.queueBudget.release(p.current.budgetBytes)
					p.current.budgetBytes = 0
				}
				p.pending = false
			case <-timeout:
				p.current = anthropicNativeScanResult{err: ErrAnthropicNativeStreamIdle}
				_ = p.body.Close()
				p.pending = false
			case <-clientGone:
				return "", errAnthropicNativeClientGone
			}
		}
		p.finished = !p.current.ok
	}
	if p.current.ok {
		return p.current.line, nil
	}
	if p.current.err != nil {
		return "", p.current.err
	}
	return "", io.EOF
}

func (p *anthropicNativeLinePump) enableInterval(interval time.Duration) {
	if p.interval <= 0 && interval > 0 {
		p.interval = interval
	}
}

func (p *anthropicNativeLinePump) Text() string { return p.current.line }
func (p *anthropicNativeLinePump) Err() error   { return p.current.err }

func (p *anthropicNativeLinePump) stop() {
	p.stopOnce.Do(func() {
		if p.done == nil {
			return
		}
		if p.body != nil {
			_ = p.body.Close()
		}
		close(p.done)
		<-p.exited
		for {
			select {
			case res := <-p.results:
				if res.budgetBytes > 0 && p.queueBudget != nil {
					p.queueBudget.release(res.budgetBytes)
				}
			default:
				return
			}
		}
	})
}

func (s *GatewayService) anthropicNativeStreamInterval() time.Duration {
	return anthropicNativeStreamInterval(s.cfg)
}

func anthropicNativeStreamInterval(cfg *config.Config) time.Duration {
	if cfg == nil || cfg.Gateway.StreamDataIntervalTimeout <= 0 {
		return 0
	}
	return time.Duration(cfg.Gateway.StreamDataIntervalTimeout) * time.Second
}
