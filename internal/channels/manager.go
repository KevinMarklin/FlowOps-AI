package channels

import (
	"context"
	"strings"
	"sync"

	"flowops-ai/internal/settings"
)

type workerEntry struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// ChannelManager coordinates per-tenant background polling workers (Telegram,
// MAX, Email IMAP) with hot reload and race-free graceful shutdown.
type ChannelManager struct {
	root            context.Context
	ingest          IngestFunc
	employeeTickets EmployeeTickets
	logger          interface {
		Info(string, ...any)
		Error(string, ...any)
	}
	statusUpdate   func(string, string, string, string)
	metadataUpdate func(string, string, map[string]string)
	workerStarter  func(ctx context.Context, tenant, channel string, cfg Config)
	mu             sync.Mutex
	workers        map[string]*workerEntry
	wg             sync.WaitGroup
}

func NewManager(root context.Context, ingest IngestFunc, logger interface {
	Info(string, ...any)
	Error(string, ...any)
}, statusUpdates ...func(string, string, string, string)) *ChannelManager {
	if root == nil {
		root = context.Background()
	}
	m := &ChannelManager{
		root:    root,
		ingest:  ingest,
		logger:  logger,
		workers: make(map[string]*workerEntry),
	}
	if len(statusUpdates) > 0 {
		m.statusUpdate = statusUpdates[0]
	}
	return m
}

func workerKey(tenant, channel string) string { return tenant + "\x00" + channel }

func (m *ChannelManager) WithEmployeeTickets(service EmployeeTickets) *ChannelManager {
	m.employeeTickets = service
	return m
}

func (m *ChannelManager) WithMetadataUpdate(update func(string, string, map[string]string)) *ChannelManager {
	m.metadataUpdate = update
	return m
}

// WithWorkerStarter overrides worker execution (used by deterministic lifecycle/race tests).
func (m *ChannelManager) WithWorkerStarter(fn func(ctx context.Context, tenant, channel string, cfg Config)) *ChannelManager {
	m.mu.Lock()
	m.workerStarter = fn
	m.mu.Unlock()
	return m
}

// ActiveWorkerCount returns the number of currently tracked running workers.
func (m *ChannelManager) ActiveWorkerCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.workers)
}

// Configure replaces only the workers belonging to tenant. Each channel has
// its own cancellation scope so one channel can be stopped independently.
func (m *ChannelManager) Configure(tenant string, cfg Config) {
	if strings.TrimSpace(tenant) == "" {
		tenant = "default"
	}
	for _, channel := range []string{ChannelTypeTelegram, ChannelTypeMax, ChannelTypeEmail} {
		m.ConfigureChannel(tenant, channel, cfg)
	}
}

func (m *ChannelManager) ConfigureChannel(tenant, channel string, cfg Config) {
	if strings.TrimSpace(tenant) == "" {
		tenant = "default"
	}
	cfg.TenantID = tenant
	if m.statusUpdate != nil {
		cfg.StatusUpdate = func(ch, status, lastError string) { m.statusUpdate(tenant, ch, status, lastError) }
	}
	if m.metadataUpdate != nil {
		cfg.MetadataUpdate = func(ch string, fields map[string]string) { m.metadataUpdate(tenant, ch, fields) }
	}
	// Stop any existing worker for this (tenant, channel) and wait for it to exit
	// before spawning its replacement so two pollers never race on the same bot/mailbox.
	m.Stop(tenant, channel)

	if cfg.BuilderConfig == nil {
		cfg.BuilderConfig = func(context.Context) (settings.BuilderConfig, error) { return settings.DefaultBuilderConfig(), nil }
	}

	shouldRun := false
	switch channel {
	case ChannelTypeTelegram:
		shouldRun = cfg.telegramPollingEnabled()
	case ChannelTypeMax:
		shouldRun = cfg.maxPollingEnabled()
	case ChannelTypeEmail:
		shouldRun = cfg.emailEnabled()
	}
	if !shouldRun {
		return
	}

	m.mu.Lock()
	customStarter := m.workerStarter
	m.mu.Unlock()

	if customStarter != nil {
		m.start(tenant, channel, func(ctx context.Context) {
			customStarter(ctx, tenant, channel, cfg)
		})
		return
	}

	switch channel {
	case ChannelTypeTelegram:
		m.start(tenant, channel, func(ctx context.Context) {
			runTelegramWithMetadata(ctx, tenant, cfg.TelegramToken, cfg.BuilderConfig, cfg.StatusUpdate, cfg.MetadataUpdate, m.ingest, m.logger, m.employeeTickets)
		})
	case ChannelTypeMax:
		m.start(tenant, channel, func(ctx context.Context) {
			runMax(ctx, cfg, m.ingest, m.logger, m.employeeTickets)
		})
	case ChannelTypeEmail:
		m.start(tenant, channel, func(ctx context.Context) {
			runEmail(ctx, cfg, m.ingest, m.logger)
		})
	}
}

func (m *ChannelManager) start(tenant, channel string, run func(context.Context)) {
	ctx, cancel := context.WithCancel(m.root)
	entry := &workerEntry{cancel: cancel, done: make(chan struct{})}
	key := workerKey(tenant, channel)

	m.mu.Lock()
	if prev := m.workers[key]; prev != nil {
		prev.cancel()
	}
	m.workers[key] = entry
	m.wg.Add(1)
	m.mu.Unlock()

	if m.logger != nil {
		m.logger.Info("channel status", "tenant_id", tenant, "channel", channel, "status", "starting")
	}

	go func() {
		defer m.wg.Done()
		defer close(entry.done)
		defer func() {
			m.mu.Lock()
			if m.workers[key] == entry {
				delete(m.workers, key)
			}
			m.mu.Unlock()
		}()
		run(ctx)
	}()
}

// Stop cancels the worker for (tenant, channel) and waits for its goroutine to exit.
func (m *ChannelManager) Stop(tenant, channel string) {
	key := workerKey(tenant, channel)
	m.mu.Lock()
	entry := m.workers[key]
	delete(m.workers, key)
	m.mu.Unlock()
	if entry != nil {
		entry.cancel()
		<-entry.done
	}
}

func (m *ChannelManager) StopTenant(tenant string) {
	for _, channel := range []string{ChannelTypeTelegram, ChannelTypeMax, ChannelTypeEmail} {
		m.Stop(tenant, channel)
	}
}

// StopAll cancels all active polling workers immediately.
func (m *ChannelManager) StopAll() {
	m.mu.Lock()
	entries := make([]*workerEntry, 0, len(m.workers))
	for k, e := range m.workers {
		entries = append(entries, e)
		delete(m.workers, k)
	}
	m.mu.Unlock()
	for _, e := range entries {
		e.cancel()
	}
}

// Shutdown stops all active workers and waits for every goroutine to finish
// or for ctx to expire.
func (m *ChannelManager) Shutdown(ctx context.Context) error {
	m.StopAll()
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
