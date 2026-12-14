package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"

	"oretrace/geo"
)

// Split settings only travel on the private menu pipe. Never put app paths
// or custom domains in general-purpose status, history or session messages.
type splitReply struct {
	SplitID     string
	Policy      *splitPolicy `json:",omitempty"`
	Revision    string
	Categories  map[string]int `json:",omitempty"`
	ProblemText string
}

func replySplit(ctx context.Context, directory string, command trayMenuCommand, menu io.Writer) error {
	reply := splitReply{SplitID: command.ID}
	var p splitPolicy
	var err error
	if command.Action == "split-read" {
		p, err = loadPolicy(directory)
		reply.Categories = geo.Counts()
	} else {
		ctx, cancel := context.WithTimeout(ctx, 350*time.Millisecond)
		defer cancel()
		p, err = changePolicy(ctx, directory, func(current *splitPolicy) error {
			if command.Policy == nil {
				return errors.New("missing settings")
			}
			if current.revision() != command.Revision {
				return errors.New("settings changed elsewhere · reload before saving")
			}
			*current = *command.Policy
			return nil
		})
	}
	if err != nil {
		reply.ProblemText = "Cannot access split settings. Check the profile directory."
		if errors.Is(err, context.DeadlineExceeded) {
			reply.ProblemText = "Settings busy. Try again."
		} else {
			var pathErr *os.PathError
			if !errors.As(err, &pathErr) {
				reply.ProblemText = err.Error()
			}
		}
	} else {
		reply.Policy = &p
		reply.Revision = p.revision()
	}
	return json.NewEncoder(menu).Encode(reply)
}
