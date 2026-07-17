package infoflow

import (
	"sync"
	"time"
)

type clientMessageIDGenerator struct {
	mu   sync.Mutex
	last int64
	now  func() time.Time
}

func (g *clientMessageIDGenerator) Next() int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	value := g.now().UnixMilli()
	if value <= g.last {
		value = g.last + 1
	}
	if value <= 0 {
		value = 1
	}
	g.last = value
	return value
}
