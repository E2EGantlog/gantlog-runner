package runner

import (
	"bytes"
	"context"
	"sync"
	"time"

	"github.com/E2EGantlog/gantlog-runner/internal/mask"
)

// logSender es lo que necesita el log del cliente (para probarlo sin red).
type logSender interface {
	Log(ctx context.Context, jobID string, seq int, text string) (bool, error)
}

// logSink junta la salida del trabajo, la enmascara por líneas completas y la manda a Gantlog en trozos numerados
// (cada segundo o al llegar a 64 KB). Un trozo que falla se reintenta con el mismo número: Gantlog no lo duplica.
type logSink struct {
	ctx      context.Context
	client   logSender
	jobID    string
	masker   *mask.Masker
	onCancel func()

	mu      sync.Mutex
	partial []byte // línea sin terminar
	pending bytes.Buffer
	seq     int
	closed  bool
	done    chan struct{}
	flushMu sync.Mutex
}

const chunkSize = 64 << 10

func newLogSink(ctx context.Context, client logSender, jobID string, masker *mask.Masker, onCancel func()) *logSink {
	s := &logSink{ctx: ctx, client: client, jobID: jobID, masker: masker, onCancel: onCancel, done: make(chan struct{})}
	go s.loop()
	return s
}

// Write recibe la salida del proceso.
func (s *logSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	s.partial = append(s.partial, p...)
	if i := bytes.LastIndexByte(s.partial, '\n'); i >= 0 {
		s.pending.WriteString(s.masker.Mask(string(s.partial[:i+1])))
		s.partial = append([]byte(nil), s.partial[i+1:]...)
	}
	// Una línea enorme sin salto se manda igual al pasar el tope.
	if len(s.partial) > chunkSize {
		s.pending.WriteString(s.masker.Mask(string(s.partial)))
		s.partial = nil
	}
	big := s.pending.Len() >= chunkSize
	s.mu.Unlock()
	if big {
		s.flush()
	}
	return len(p), nil
}

// Line escribe una línea propia del runner (prefijo «[gantlog]»).
func (s *logSink) Line(text string) {
	s.Write([]byte("\x1b[36m[gantlog]\x1b[0m " + text + "\n"))
}

func (s *logSink) loop() {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-t.C:
			s.flush()
		}
	}
}

func (s *logSink) flush() {
	s.flushMu.Lock()
	defer s.flushMu.Unlock()
	s.mu.Lock()
	if s.pending.Len() == 0 {
		s.mu.Unlock()
		return
	}
	text := s.pending.String()
	s.pending.Reset()
	seq := s.seq
	s.seq++
	s.mu.Unlock()
	for attempt := 0; attempt < 5; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		stop, err := s.client.Log(ctx, s.jobID, seq, text)
		cancel()
		if err == nil {
			if stop && s.onCancel != nil {
				s.onCancel()
			}
			return
		}
		time.Sleep(time.Duration(attempt+1) * time.Second)
	}
}

// Close manda lo que quedó (también la última línea sin salto).
func (s *logSink) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	if len(s.partial) > 0 {
		s.pending.WriteString(s.masker.Mask(string(s.partial)) + "\n")
		s.partial = nil
	}
	s.mu.Unlock()
	close(s.done)
	s.flush()
	s.flush()
}
