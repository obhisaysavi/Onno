package drive

import (
	"context"
	"sync"
	"time"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/store"
)

type subscriber struct {
	id        uint64
	principal *auth.Principal
	userID    string
	tokenID   string
	ch        chan store.ChangeEvent
	cancel    context.CancelFunc
}

// EventSubscription represents an active permission-filtered SSE event stream subscription.
type EventSubscription struct {
	Events <-chan store.ChangeEvent
	Done   <-chan struct{}
	Close  func()
}

// EventHub broadcasts real-time file change events to connected SSE subscribers,
// enforcing per-subscriber folder permissions and immediate disconnection on token
// revocation, token expiration, or user disable.
type EventHub struct {
	auth *auth.Service
	now  func() time.Time

	mu     sync.RWMutex
	nextID uint64
	subs   map[uint64]*subscriber
}

// NewEventHub creates a new EventHub.
func NewEventHub(authSvc *auth.Service, nowFn func() time.Time) *EventHub {
	if nowFn == nil {
		nowFn = time.Now
	}
	return &EventHub{
		auth: authSvc,
		now:  nowFn,
		subs: make(map[uint64]*subscriber),
	}
}

// Subscribe registers a new subscriber tied to parentCtx and principal.
// If principal has a token with ExpiresAt, a timer automatically cancels the subscription on expiry.
func (h *EventHub) Subscribe(parentCtx context.Context, p *auth.Principal) *EventSubscription {
	ctx, cancel := context.WithCancel(parentCtx)

	var userID, tokenID string
	if p != nil {
		userID = p.User.ID
		if p.Token != nil {
			tokenID = p.Token.ID
		}
	}

	h.mu.Lock()
	h.nextID++
	id := h.nextID
	sub := &subscriber{
		id:        id,
		principal: p,
		userID:    userID,
		tokenID:   tokenID,
		ch:        make(chan store.ChangeEvent, 64),
		cancel:    cancel,
	}
	h.subs[id] = sub
	h.mu.Unlock()

	var expiryTimer *time.Timer
	if p != nil && p.Token != nil && p.Token.ExpiresAt != nil {
		remaining := p.Token.ExpiresAt.Sub(h.now().UTC())
		if remaining <= 0 {
			cancel()
		} else {
			expiryTimer = time.AfterFunc(remaining, cancel)
		}
	}

	var closeOnce sync.Once
	closeFn := func() {
		closeOnce.Do(func() {
			if expiryTimer != nil {
				expiryTimer.Stop()
			}
			cancel()
			h.mu.Lock()
			delete(h.subs, id)
			h.mu.Unlock()
		})
	}

	go func() {
		<-ctx.Done()
		closeFn()
	}()

	return &EventSubscription{
		Events: sub.ch,
		Done:   ctx.Done(),
		Close:  closeFn,
	}
}

// Publish delivers ev to all active subscribers authorized to read ev.PathNFC.
func (h *EventHub) Publish(ev store.ChangeEvent) {
	h.mu.RLock()
	subs := make([]*subscriber, 0, len(h.subs))
	for _, s := range h.subs {
		subs = append(subs, s)
	}
	h.mu.RUnlock()

	ctx := context.Background()
	for _, s := range subs {
		if h.auth != nil && !h.auth.CanAccessPath(ctx, s.principal, ev.PathNFC, store.ModeRead) {
			continue
		}
		select {
		case s.ch <- ev:
		default:
			// Slow consumer: drop oldest buffered event to avoid blocking writers.
			select {
			case <-s.ch:
			default:
			}
			select {
			case s.ch <- ev:
			default:
			}
		}
	}
}

// RevokeToken immediately disconnects all active SSE streams authenticated with tokenID.
func (h *EventHub) RevokeToken(tokenID string) {
	if tokenID == "" {
		return
	}
	h.mu.RLock()
	var toCancel []context.CancelFunc
	for _, s := range h.subs {
		if s.tokenID == tokenID {
			toCancel = append(toCancel, s.cancel)
		}
	}
	h.mu.RUnlock()
	for _, c := range toCancel {
		c()
	}
}

// RevokeUser immediately disconnects all active SSE streams belonging to userID.
func (h *EventHub) RevokeUser(userID string) {
	if userID == "" {
		return
	}
	h.mu.RLock()
	var toCancel []context.CancelFunc
	for _, s := range h.subs {
		if s.userID == userID {
			toCancel = append(toCancel, s.cancel)
		}
	}
	h.mu.RUnlock()
	for _, c := range toCancel {
		c()
	}
}
