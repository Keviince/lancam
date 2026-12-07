package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
)

type slotPreference struct {
	mu    sync.Mutex
	path  string
	count int
}

func loadSlotPreference(config string) (*slotPreference, error) {
	p := &slotPreference{path: filepath.Join(config, "slots.json"), count: defaultSlots}
	data, err := os.ReadFile(p.path)
	if errors.Is(err, os.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &p.count); err != nil {
		return nil, err
	}
	if p.count < 1 || p.count > maxSlots {
		return nil, errors.New("虚拟摄像头数量必须在 1 到 8 之间")
	}
	return p, nil
}

func (p *slotPreference) savedCount() int {
	if p == nil {
		return defaultSlots
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.count
}

func (p *slotPreference) save(count int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := writePreference(p.path, count); err != nil {
		return err
	}
	p.count = count
	return nil
}
