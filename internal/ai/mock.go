package ai

import (
	"context"
	"sync"
)

// Mock is an in-memory Client for tests and demos. Respond decides the reply
// for each request; every request is recorded for later assertions.
type Mock struct {
	Respond func(req Request) (string, error)

	mu    sync.Mutex
	calls []Request
}

func (m *Mock) Name() string { return "mock" }

func (m *Mock) Generate(ctx context.Context, req Request) (*Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.calls = append(m.calls, req)
	m.mu.Unlock()
	if m.Respond == nil {
		return nil, ErrNoClient
	}
	text, err := m.Respond(req)
	if err != nil {
		return nil, err
	}
	if req.Schema != nil {
		if text, err = CleanJSON(text); err != nil {
			return nil, err
		}
	}
	return &Response{Provider: "mock", Model: "mock", Text: text}, nil
}

// Calls returns a copy of the recorded requests.
func (m *Mock) Calls() []Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Request(nil), m.calls...)
}
