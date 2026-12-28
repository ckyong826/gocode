package journal

import (
	"errors"
	"sync"
)

const (
	MaxAgentBufferBytes int64 = 64 << 20
	MaxRootBufferBytes  int64 = 192 << 20
)

var ErrManagedMemoryLimit = errors.New("managed buffer memory limit exceeded")

// MemoryPool enforces per-agent (64 MiB) and root (192 MiB) managed buffer caps.
type MemoryPool struct {
	mu       sync.Mutex
	agentCap int64
	rootCap  int64
	rootUsed int64
	agents   map[string]int64
}

func NewMemoryPool(agentCap, rootCap int64) *MemoryPool {
	if agentCap <= 0 {
		agentCap = MaxAgentBufferBytes
	}
	if rootCap <= 0 {
		rootCap = MaxRootBufferBytes
	}
	return &MemoryPool{
		agentCap: agentCap,
		rootCap:  rootCap,
		agents:   make(map[string]int64),
	}
}

func (p *MemoryPool) Acquire(agentID string, n int64) error {
	if n < 0 {
		return errors.New("negative managed buffer size")
	}
	if n == 0 {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	agentUsed := p.agents[agentID]
	if n > p.agentCap-agentUsed || n > p.rootCap-p.rootUsed {
		return ErrManagedMemoryLimit
	}
	p.agents[agentID] = agentUsed + n
	p.rootUsed += n
	return nil
}

func (p *MemoryPool) Release(agentID string, n int64) {
	if n <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	agentUsed := p.agents[agentID]
	if n > agentUsed {
		n = agentUsed
	}
	p.agents[agentID] = agentUsed - n
	if p.agents[agentID] == 0 {
		delete(p.agents, agentID)
	}
	p.rootUsed -= n
	if p.rootUsed < 0 {
		p.rootUsed = 0
	}
}

func (p *MemoryPool) Usage(agentID string) (agentBytes, rootBytes int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.agents[agentID], p.rootUsed
}
