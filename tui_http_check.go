package main

import (
	"context"
	"fmt"
	"os/exec"
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"
)

const (
	httpCheckFrameInterval = 16 * time.Millisecond
	httpCheckFrameResults  = 32
)

type httpCheckEvent struct {
	stream      <-chan profileHTTPCheck
	results     []profileHTTPCheck
	done        bool
	missingCore bool
}

type httpCheckBatch struct {
	cancel     context.CancelFunc
	stream     <-chan profileHTTPCheck
	previous   map[string]profileHTTPCheck
	scope      string
	finished   int
	passed     int
	stopping   bool
	sortByHTTP bool
}

func readHTTPCheck(ctx context.Context, stream <-chan profileHTTPCheck) tea.Cmd {
	return func() tea.Msg {
		select {
		case <-ctx.Done():
			return nil
		case result, ok := <-stream:
			event := httpCheckEvent{stream: stream, done: !ok}
			if !ok {
				return event
			}
			event.results = append(make([]profileHTTPCheck, 0, httpCheckFrameResults), result)
			// Give results from concurrent requests one frame to arrive together.
			timer := time.NewTimer(httpCheckFrameInterval)
			defer timer.Stop()
			for len(event.results) < httpCheckFrameResults {
				select {
				case <-ctx.Done():
					return nil
				case <-timer.C:
					return event
				case result, ok := <-stream:
					if !ok {
						event.done = true
						return event
					}
					event.results = append(event.results, result)
				}
			}
			return event
		}
	}
}

func (m *tuiModel) toggleHTTPCheck() tea.Cmd {
	if batch := m.httpBatch; batch != nil {
		batch.stopping = true
		batch.cancel()
		return nil
	}
	profiles := slices.Clone(m.filtered())
	if len(profiles) == 0 {
		m.httpNote = "No servers in this list to check"
		return nil
	}
	cfg := m.config
	if cfg.ProbeURL == "" {
		m.httpNote = "HTTP ping disabled · Set --probe-url to enable"
		return nil
	}
	if m.httpChecks == nil {
		m.httpChecks = make(map[string]profileHTTPCheck)
	}
	ctx, cancel := context.WithCancel(m.ctx)
	results := make(chan profileHTTPCheck, httpCheckWorkers)
	batch := &httpCheckBatch{
		cancel: cancel, stream: results, previous: make(map[string]profileHTTPCheck, len(profiles)),
		sortByHTTP: m.sortByHTTP,
	}
	if len(m.collections) > 0 {
		group := m.collections[m.collectionIndex()]
		batch.scope = " · " + group.name + group.suffix
	}
	if m.filter != "" {
		batch.scope += " (filtered)"
	}
	for _, p := range profiles {
		batch.previous[p.ID] = m.httpChecks[p.ID]
		m.httpChecks[p.ID] = profileHTTPCheck{label: httpCheckPending}
	}
	m.httpBatch, m.httpNote = batch, ""
	// PATH can include slow mounts. Resolve it in the tracked worker,
	// before starting any probes. Never call WaitGroup.Go from a tea.Cmd.
	resolved := make(chan bool, 1)
	m.workers.Go(func() {
		defer close(results)
		path, err := exec.LookPath(cfg.Xray)
		resolved <- err == nil
		if err != nil || ctx.Err() != nil {
			return
		}
		cfg.Xray = path
		runProfileHTTPChecks(ctx, cfg, profiles, func(result profileHTTPCheck) {
			select {
			case results <- result:
			case <-ctx.Done():
			}
		})
	})
	read := readHTTPCheck(m.ctx, results)
	return func() tea.Msg {
		if !<-resolved {
			return httpCheckEvent{stream: results, done: true, missingCore: true}
		}
		return read()
	}
}

func (m *tuiModel) handleHTTPCheck(event httpCheckEvent) tea.Cmd {
	batch := m.httpBatch
	if batch == nil || event.stream != batch.stream {
		return nil
	}
	m.applyHTTPCheck(batch, event)
	if event.done {
		return nil
	}
	return readHTTPCheck(m.ctx, batch.stream)
}

func (m *tuiLibrary) applyHTTPCheck(batch *httpCheckBatch, event httpCheckEvent) {
	for _, result := range event.results {
		batch.finished++
		if result.ok {
			batch.passed++
		}
		m.httpChecks[result.id] = result
	}
	if !event.done {
		return
	}
	batch.cancel()
	m.httpBatch = nil
	if batch.stopping || event.missingCore {
		for id, previous := range batch.previous {
			if m.httpChecks[id].label != httpCheckPending {
				continue
			}
			if previous.label == "" {
				delete(m.httpChecks, id)
			} else {
				m.httpChecks[id] = previous
			}
		}
		if event.missingCore && !batch.stopping {
			m.httpNote = "HTTP ping needs Xray · Check --xray"
			m.applyHTTPSort(batch.sortByHTTP)
			return
		}
		m.httpNote = fmt.Sprintf("HTTP ping canceled · %d/%d checked", batch.finished, len(batch.previous))
	} else {
		m.httpNote = fmt.Sprintf("HTTP ping · %d/%d OK", batch.passed, len(batch.previous))
	}
	m.httpNote += batch.scope
	m.applyHTTPSort(batch.sortByHTTP)
}

func (m tuiLibrary) httpCheckStatus() string {
	if batch := m.httpBatch; batch != nil {
		if batch.stopping {
			return "Stopping HTTP ping…"
		}
		note := fmt.Sprintf("HTTP ping · %d/%d checked · P cancel", batch.finished, len(batch.previous))
		if batch.sortByHTTP != m.sortByHTTP {
			note += " · sort queued"
		}
		return note + batch.scope
	}
	return m.httpNote
}
