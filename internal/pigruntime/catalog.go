package pigruntime

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/MichaelKinsy/PiG/ai"
)

const (
	catalogRefreshTimeout   = 5 * time.Second
	modelListRefreshTimeout = 15 * time.Second
)

// modelLists is the state of the model-list refreshes: the forced fetch of a
// provider whose model is unknown and the background refreshes of the providers
// in use.
type modelLists struct {
	// mu guards every field but refreshes, whose Add also runs under it so that
	// none starts after stopRefresh has run.
	mu sync.Mutex
	// refreshed holds the outcome of each provider's catalog fetch; a
	// present key means it ran. fetching holds a channel closed when the
	// provider's fetch in flight ends.
	refreshed map[string]error
	fetching  map[string]chan struct{}
	// used holds the providers whose models this process resolved. stopRefresh
	// is set once StartModelListRefresh has run.
	used        map[string]struct{}
	stopRefresh context.CancelFunc
	// refreshCtx lives until stopRefresh; refreshLateLocked derives from it.
	refreshCtx context.Context
	// refreshes counts the startup refresh and the refreshes of providers first
	// used after start.
	refreshes sync.WaitGroup
}

// refreshModels fetches provider's model list from the remote catalog, once
// per provider per process, and returns the failure if there was one. The first
// caller for a provider fetches; concurrent callers for it wait for that
// outcome or for their own context, and other providers do not wait. provider
// must be known and have a credential. A fetch cut short by its caller's own
// context is not remembered: a later call, or a waiter, fetches again.
//
// It relies on PiG v0.9.0: a list request to PiG's catalog host runs only
// when the provider is configured, carries no credential and renews no
// sign-in (RefreshModelsAuthConfigured), while openrouter and radius are asked
// with their own credential; an unset AllowNetwork leaves PiG's offline gate
// in force (PI_OFFLINE set at all, else PIG_OFFLINE set to 1, true or yes);
// and Force skips the four-hour freshness window of the stored list. Recheck
// on a bump.
func (r *Runtime) refreshModels(ctx context.Context, provider string) error {
	for {
		r.lists.mu.Lock()
		if err, ok := r.lists.refreshed[provider]; ok {
			r.lists.mu.Unlock()
			return err
		}
		if done, ok := r.lists.fetching[provider]; ok {
			r.lists.mu.Unlock()
			select {
			case <-done:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		done := make(chan struct{})
		r.lists.fetching[provider] = done
		r.lists.mu.Unlock()

		err := r.fetchModels(ctx, provider)

		r.lists.mu.Lock()
		delete(r.lists.fetching, provider)
		if ctx.Err() == nil {
			r.lists.refreshed[provider] = err
		}
		r.lists.mu.Unlock()
		close(done)
		return err
	}
}

func (r *Runtime) fetchModels(ctx context.Context, provider string) error {
	ctx, cancel := context.WithTimeout(ctx, catalogRefreshTimeout)
	defer cancel()
	res := r.svcs.ModelRuntime().Refresh(ctx, ai.ModelsRefreshOptions{Providers: []string{provider}, Force: new(true)})
	err := res.Errors[provider]
	if err == nil && res.Aborted {
		err = ctx.Err()
	}
	if err == nil {
		return nil
	}
	err = &ModelListError{Provider: provider, Err: reword(err)}
	slog.Warn("failed to refresh the model list", "provider", provider, "error", err)
	return err
}

// StartModelListRefresh refreshes in the background the model lists of the
// providers whose models this process has resolved, so a known model's window,
// prices and base URL follow the catalog. Failures are only logged. It runs
// after the start checks and never while a forced fetch can be in flight;
// Close cancels it and waits. A provider first resolved after it has run is
// refreshed once by refreshLateLocked.
//
// It relies on PiG v0.9.0: a nil Providers selects every provider,
// hence the return on no used provider; a later refresh of a provider cancels
// one in flight and the cancelled one reports no error, so a refresh begun
// during a forced fetch would make that fetch return no list; an unset Force
// skips the request while the stored list was checked under four hours ago;
// and an unset AllowNetwork leaves PiG's offline gate in force. Recheck on a
// bump. The late refresh holds the provider's fetching slot, so a forced fetch
// for it waits for the refresh instead of cancelling it.
func (r *Runtime) StartModelListRefresh() {
	r.lists.mu.Lock()
	defer r.lists.mu.Unlock()
	providers := slices.Sorted(maps.Keys(r.lists.used))
	r.lists.refreshCtx, r.lists.stopRefresh = context.WithCancel(context.Background())
	ctx, cancel := context.WithTimeout(r.lists.refreshCtx, modelListRefreshTimeout)
	r.lists.refreshes.Add(1)
	go func() {
		defer r.lists.refreshes.Done()
		defer cancel()
		if len(providers) == 0 {
			return
		}
		r.refreshModelList(ctx, providers)
	}()
}

// refreshLateLocked refreshes in the background the model list of a provider
// first used after StartModelListRefresh. The caller holds lists.mu, in the section that added the
// provider to used, so no forced fetch can slip in before the slot is taken.
// It leaves refreshed unset: a forced fetch waiting on the slot then fetches.
func (r *Runtime) refreshLateLocked(provider string) {
	if r.lists.refreshCtx == nil || r.lists.refreshCtx.Err() != nil {
		return
	}
	done := make(chan struct{})
	r.lists.fetching[provider] = done
	r.lists.refreshes.Add(1)
	go func() {
		defer r.lists.refreshes.Done()
		ctx, cancel := context.WithTimeout(r.lists.refreshCtx, modelListRefreshTimeout)
		defer cancel()
		r.refreshModelList(ctx, []string{provider})
		r.lists.mu.Lock()
		delete(r.lists.fetching, provider)
		r.lists.mu.Unlock()
		close(done)
	}()
}

func (r *Runtime) refreshModelList(ctx context.Context, providers []string) {
	res := r.svcs.ModelRuntime().Refresh(ctx, ai.ModelsRefreshOptions{Providers: providers})
	if errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	for _, provider := range slices.Sorted(maps.Keys(res.Errors)) {
		slog.Debug("failed to refresh the model list", "provider", provider, "error", reword(res.Errors[provider]))
	}
	if res.Aborted && ctx.Err() != nil {
		slog.Debug("model list refresh timed out", "providers", providers)
	}
}
