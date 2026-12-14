package main

import (
	"context"
	"encoding/json"
	"net"
	"time"
)

func writeTraySnapshot(c net.Conn, snapshot traySnapshot) error {
	_ = c.SetWriteDeadline(time.Now().Add(250 * time.Millisecond))
	return json.NewEncoder(c).Encode(snapshot)
}

// Only the session loop mutates the registry. Each window has its own
// bounded FIFO, preserving transitions without stalling other windows.
type trayViews map[net.Conn]chan traySnapshot

func (v trayViews) attach(ctx context.Context, c net.Conn, initial traySnapshot) {
	queue := make(chan traySnapshot, 16)
	v[c] = queue
	queue <- initial
	go func() {
		defer c.Close()
		for {
			select {
			case <-ctx.Done():
				return
			case snapshot, ok := <-queue:
				if !ok || writeTraySnapshot(c, snapshot) != nil {
					return
				}
			}
		}
	}()
}

func (v trayViews) detach(c net.Conn) {
	if queue := v[c]; queue != nil {
		delete(v, c)
		close(queue)
	}
	c.Close()
}

func (v trayViews) publish(snapshot traySnapshot) {
	for c, queue := range v {
		select {
		case queue <- snapshot:
		default:
			v.detach(c)
		}
	}
}
