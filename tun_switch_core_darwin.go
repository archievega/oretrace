package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/xtls/xray-core/app/proxyman"
	manager "github.com/xtls/xray-core/app/proxyman/outbound"
	"github.com/xtls/xray-core/app/router"
	"github.com/xtls/xray-core/common"
	"github.com/xtls/xray-core/common/serial"
	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/features/extension"
	"github.com/xtls/xray-core/features/outbound"
	"github.com/xtls/xray-core/features/routing"
	_ "github.com/xtls/xray-core/main/distro/all"
	"github.com/xtls/xray-core/transport"
	"google.golang.org/protobuf/types/known/emptypb"
)

type coreChange struct {
	Action string
	Config json.RawMessage `json:",omitempty"`
}

// Xray's selector reads a cached map before taking the manager lock. Protect
// cache replacement on live Add/Remove against concurrent pool observations.
type liveManager struct {
	*manager.Manager
	mu sync.RWMutex
}

func (m *liveManager) Select(tags []string) []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.Manager.Select(tags)
}
func (m *liveManager) AddHandler(ctx context.Context, h outbound.Handler) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Manager.AddHandler(ctx, &drainingHandler{Handler: h})
}
func (m *liveManager) RemoveHandler(ctx context.Context, tag string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Manager.RemoveHandler(ctx, tag)
}

// Established connections finish on the outbound they originally selected.
type drainingHandler struct {
	outbound.Handler
	mu      sync.RWMutex
	retired bool
}

func (h *drainingHandler) Dispatch(ctx context.Context, link *transport.Link) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.retired {
		common.Interrupt(link.Reader)
		common.Close(link.Writer)
		return
	}
	h.Handler.Dispatch(ctx, link)
}
func (h *drainingHandler) retire() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.retired = true
	h.Handler.Close()
}

// This registration is private to the disposable core subprocess. It replaces
// only its outbound manager and never exposes a network control API.
func installLiveManager(cfg *core.Config) error {
	if err := common.RegisterConfig((*emptypb.Empty)(nil), func(ctx context.Context, _ interface{}) (interface{}, error) {
		m, err := manager.New(ctx, &proxyman.OutboundConfig{})
		return &liveManager{Manager: m}, err
	}); err != nil {
		return err
	}
	for i, app := range cfg.App {
		if app.Type == serial.ToTypedMessage(&proxyman.OutboundConfig{}).Type {
			cfg.App[i] = serial.ToTypedMessage(&emptypb.Empty{})
			return nil
		}
	}
	return errors.New("missing Xray manager")
}

type liveGroup struct {
	tags   []string
	routes *router.Config
}
type liveTUNCore struct {
	server            *core.Instance
	routes            *router.Router
	handlers          outbound.Manager
	active, candidate liveGroup
	committed         bool
}

func parseGroup(config *core.Config) liveGroup {
	var group liveGroup
	for _, app := range config.App {
		if app.Type == serial.ToTypedMessage(&router.Config{}).Type {
			cfg, err := app.GetInstance()
			if err == nil {
				group.routes, _ = cfg.(*router.Config)
			}
		}
	}
	for _, h := range config.Outbound {
		if strings.HasPrefix(h.Tag, "member-") || strings.HasPrefix(h.Tag, "single-") {
			group.tags = append(group.tags, h.Tag)
		}
	}
	return group
}

func openLiveCore(data []byte) (*liveTUNCore, error) {
	cfg, err := core.LoadConfig("json", bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if err = installLiveManager(cfg); err != nil {
		return nil, err
	}
	instance, err := core.New(cfg)
	if err != nil {
		return nil, err
	}
	if err = instance.Start(); err != nil {
		_ = instance.Close()
		return nil, err
	}
	r, _ := instance.GetFeature(routing.RouterType()).(*router.Router)
	return &liveTUNCore{server: instance, active: parseGroup(cfg), routes: r, handlers: instance.GetFeature(outbound.ManagerType()).(outbound.Manager)}, nil
}

func (c *liveTUNCore) remove(tags []string) {
	for _, tag := range tags {
		h, ok := c.handlers.GetHandler(tag).(*drainingHandler)
		if ok && c.handlers.RemoveHandler(context.Background(), tag) == nil {
			go h.retire()
		}
	}
}

func (c *liveTUNCore) stage(raw []byte) bool {
	cfg, err := core.LoadConfig("json", bytes.NewReader(raw))
	if err != nil {
		return false
	}
	next := parseGroup(cfg)
	if next.routes == nil || len(next.routes.Rule) == 0 || len(next.tags) == 0 || len(next.tags) != len(cfg.Outbound) {
		return false
	}
	for i, h := range cfg.Outbound {
		if c.handlers.GetHandler(h.Tag) != nil {
			c.remove(next.tags[:i])
			return false
		}
		if core.AddOutboundHandler(c.server, h) != nil {
			c.remove(next.tags[:i+1])
			return false
		}
	}
	// Candidate traffic enters only on the private authenticated SOCKS port.
	// All other traffic keeps the previous route table until commit.
	probe := &router.RoutingRule{InboundTag: []string{candidateInbound}, TargetTag: next.routes.Rule[len(next.routes.Rule)-1].TargetTag}
	combined := &router.Config{
		Rule:          append([]*router.RoutingRule{probe}, c.active.routes.Rule...),
		BalancingRule: append(append([]*router.BalancingRule{}, c.active.routes.BalancingRule...), next.routes.BalancingRule...),
	}
	if c.routes.ReloadRules(combined, false) != nil {
		c.remove(next.tags)
		return false
	}
	c.candidate = next
	if len(next.tags) > 1 {
		if obs, ok := c.server.GetFeature(extension.ObservatoryType()).(extension.BurstObservatory); ok {
			go obs.Check(next.tags)
		}
	}
	return true
}
func (c *liveTUNCore) change(msg coreChange) bool {
	if c.routes == nil || c.active.routes == nil {
		return false
	}
	if msg.Action == "stage" {
		return c.candidate.routes == nil && c.stage(msg.Config)
	}
	if c.candidate.routes == nil {
		return false
	}
	switch msg.Action {
	case "commit":
		if c.committed || c.routes.ReloadRules(c.candidate.routes, false) != nil {
			return false
		}
		c.committed = true
		return true
	case "confirm":
		if !c.committed {
			return false
		}
		c.active, c.candidate = c.candidate, c.active
	case "rollback":
		if c.routes.ReloadRules(c.active.routes, false) != nil {
			return false
		}
	default:
		return false
	}
	c.remove(c.candidate.tags)
	c.candidate = liveGroup{}
	c.committed = false
	return true
}

func (c *liveTUNCore) serve(in <-chan coreChange) {
	for msg := range in {
		if c.change(msg) {
			fmt.Println("oretrace-ok")
		} else {
			fmt.Println("oretrace-rejected")
		}
	}
}
