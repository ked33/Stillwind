package main

import (
	"bytes"
	"strings"
	"sync"
)

const coreLogLimit = 32 << 10

type coreLog struct {
	mu sync.Mutex
	data []byte
	next int
	full bool
}

func (log *coreLog) Write(p []byte) (int, error) {
	log.mu.Lock()
	defer log.mu.Unlock()
	if log.data == nil {
		log.data = make([]byte, coreLogLimit)
	}
	if len(p) >= coreLogLimit {
		copy(log.data, p[len(p)-coreLogLimit:])
		log.next, log.full = 0, true
		return len(p), nil
	}
	first := copy(log.data[log.next:], p)
	log.next += first
	if log.next == coreLogLimit {
		log.next, log.full = 0, true
	}
	log.next += copy(log.data[log.next:], p[first:])
	return len(p), nil
}

func (log *coreLog) snapshot() string {
	log.mu.Lock()
	defer log.mu.Unlock()
	data := log.data[:log.next]
	if log.full {
		data = make([]byte, 0, coreLogLimit)
		data = append(data, log.data[log.next:]...)
		data = append(data, log.data[:log.next]...)
		if index := bytes.IndexByte(data, '\n'); index >= 0 {
			data = data[index+1:]
		}
	}
	return strings.TrimSpace(strings.ToValidUTF8(string(data), "�"))
}

func (log *coreLog) clear() {
	log.mu.Lock()
	defer log.mu.Unlock()
	log.data, log.next, log.full = nil, 0, false
}
