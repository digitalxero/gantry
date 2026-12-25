package gantry

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"
)

// Read the channel before inspecting the queue so a concurrent commit
// cannot be missed. Each swap hands its caller the sole right to close it.
type wakeup struct{ slot atomic.Pointer[chan struct{}] }

func (s *wakeup) broadcast() {
	ch := make(chan struct{})
	if old := s.slot.Swap(&ch); old != nil {
		close(*old)
	}
}
func (s *wakeup) wait() <-chan struct{} { return *s.slot.Load() }

type wakeBus struct {
	ctx    context.Context
	peers  []string
	key    []byte
	local  map[string]*wakeup
	topics map[string]*wakeup
	slots  chan struct{}
	client *http.Client
}

type announcement struct {
	Timestamp int64    `json:"time"`
	Topics    []string `json:"topics"`
}

func signature(key, data []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil))
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func newBus(ctx context.Context, c *hubConfig, local map[string]*wakeup) *wakeBus {
	b := &wakeBus{ctx: ctx, peers: c.WakePeers, key: []byte(c.wakeSecret), local: local,
		topics: map[string]*wakeup{}, slots: make(chan struct{}, 32),
		client: &http.Client{Timeout: 3 * time.Second, CheckRedirect: noRedirect}}
	for name, bell := range local {
		b.topics[signature(b.key, []byte("topic/"+name))] = bell
	}
	return b
}

// The bus carries only opaque wakeups. The authenticated controller must
// still acquire a lease in the database, even if a message is replayed.
func (b *wakeBus) publish(ids ...string) {
	msg := announcement{Timestamp: time.Now().Unix()}
	for _, id := range ids {
		if signal := b.local[id]; signal != nil {
			signal.broadcast()
			msg.Topics = append(msg.Topics, signature(b.key, []byte("topic/"+id)))
		}
	}
	if len(b.peers) == 0 || len(msg.Topics) == 0 {
		return
	}
	body, _ := json.Marshal(msg)
	for _, peer := range b.peers {
		select {
		case b.slots <- struct{}{}:
			go b.send(peer, body)
		default:
			slog.Warn("peer wakeup capacity reached, work remains queued")
		}
	}
}
func (b *wakeBus) send(peer string, body []byte) {
	defer func() { <-b.slots }()
	req, err := http.NewRequestWithContext(b.ctx, "POST", peer+"/internal/wake", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("X-Gantry-Wake", signature(b.key, body))
	resp, err := b.client.Do(req)
	if err == nil {
		defer closeResource(resp.Body)
		if resp.StatusCode == 204 {
			return
		}
	}
	if b.ctx.Err() == nil {
		slog.Warn("peer wakeup missed, work remains queued", "peer", peer)
	}
}
func (b *wakeBus) receive(w http.ResponseWriter, r *http.Request) {
	if len(b.key) == 0 {
		http.NotFound(w, r)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	var msg announcement
	now := time.Now().Unix()
	if err != nil || !hmac.Equal([]byte(signature(b.key, body)), []byte(r.Header.Get("X-Gantry-Wake"))) ||
		json.Unmarshal(body, &msg) != nil || msg.Timestamp < now-30 || msg.Timestamp > now+30 {
		http.Error(w, "invalid wakeup", http.StatusForbidden)
		return
	}
	for _, topic := range msg.Topics {
		if signal := b.topics[topic]; signal != nil {
			signal.broadcast()
		}
	}
	w.WriteHeader(204)
}
