package panel

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"anypanel2/internal/model"
)

// pushSink is a push service: it records what reaches it and answers with the status it was told to.
type pushSink struct {
	mu     sync.Mutex
	status int
	hits   map[string]int // path -> messages
	auth   string
}

func (p *pushSink) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.hits[r.URL.Path]++
	p.auth = r.Header.Get("Authorization")
	w.WriteHeader(p.status)
}

func (p *pushSink) count(path string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hits[path]
}

func newDevice(t *testing.T, srv *httptest.Server, path string) PushSubscribeInput {
	t.Helper()
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding.EncodeToString
	return PushSubscribeInput{Endpoint: srv.URL + path, P256dh: enc(k.PublicKey().Bytes()), Auth: enc(make([]byte, 16)), Label: "iPhone"}
}

func TestPushDevicesAndEvents(t *testing.T) {
	ctx := context.Background()
	e := newServersEnv(t)
	svc := e.svc
	sink := &pushSink{status: 201, hits: map[string]int{}}
	srv := httptest.NewTLSServer(sink)
	defer srv.Close()
	svc.PushHTTP = srv.Client()

	info, err := svc.PushInfo(ctx)
	if err != nil || len(info.PublicKey) != 87 || len(info.Devices) != 0 {
		t.Fatalf("the keys are made on first use: %v %+v", err, info)
	}
	if again, _ := svc.PushInfo(ctx); again.PublicKey != info.PublicKey {
		t.Fatal("the key must not change between calls")
	}

	// Two phones: one wants everything, the other only payments.
	a, err := svc.PushSubscribe(ctx, newDevice(t, srv, "/a"))
	if err != nil || len(a.Events) != 3 {
		t.Fatalf("by default a device gets every kind: %v %+v", err, a)
	}
	b, err := svc.PushSubscribe(ctx, func() PushSubscribeInput { d := newDevice(t, srv, "/b"); d.Events = []string{"paid"}; return d }())
	if err != nil || len(b.Events) != 1 {
		t.Fatalf("%v %+v", err, b)
	}
	if _, err := svc.PushSubscribe(ctx, PushSubscribeInput{Endpoint: "http://x.example/a", P256dh: "AA", Auth: "AA"}); !isInvalid(err) {
		t.Fatalf("a bad subscription is refused: %v", err)
	}
	if _, err := svc.PushSubscribe(ctx, func() PushSubscribeInput { d := newDevice(t, srv, "/c"); d.Events = []string{"spam"}; return d }()); !isInvalid(err) {
		t.Fatalf("an unknown kind is refused: %v", err)
	}
	// The same phone subscribing again keeps its choice and is not counted twice.
	again := newDevice(t, srv, "/b")
	if v, _ := svc.PushSubscribe(ctx, again); len(v.Events) != 1 || v.ID != b.ID {
		t.Fatalf("a repeated subscribe keeps the choice: %+v", v)
	}

	end := e.now.Add(48 * time.Hour)
	trial, _ := svc.CreateClient(ctx, model.Client{Email: "trial_tg1", Enable: true, Trial: true, ExpiryAt: &end})
	svc.WaitNotifications()
	if sink.count("/a") != 1 || sink.count("/b") != 0 {
		t.Fatalf("a new trial reaches only the phone that asked for it: a=%d b=%d", sink.count("/a"), sink.count("/b"))
	}
	if !strings.HasPrefix(sink.auth, "vapid t=") {
		t.Fatalf("the request is signed: %q", sink.auth)
	}
	_, _ = svc.CreateClient(ctx, model.Client{Email: "alice", Enable: true})
	svc.WaitNotifications()
	if sink.count("/a") != 2 || sink.count("/b") != 0 {
		t.Fatalf("a new user: a=%d b=%d", sink.count("/a"), sink.count("/b"))
	}
	if _, err := svc.ActivateClient(ctx, trial.ID, ActivateInput{Days: 30, OrderID: "o1"}); err != nil {
		t.Fatal(err)
	}
	svc.WaitNotifications()
	if sink.count("/a") != 3 || sink.count("/b") != 1 {
		t.Fatalf("a payment reaches both: a=%d b=%d", sink.count("/a"), sink.count("/b"))
	}
	// The same payment reported again is not news.
	_, _ = svc.ActivateClient(ctx, trial.ID, ActivateInput{Days: 30, OrderID: "o1"})
	svc.WaitNotifications()
	if sink.count("/a") != 3 {
		t.Fatalf("a repeated order must stay quiet: %d", sink.count("/a"))
	}

	// Changing the choice, the test message, removal.
	if v, err := svc.PushSetEvents(ctx, a.ID, []string{"user"}); err != nil || len(v.Events) != 1 {
		t.Fatalf("%v %+v", err, v)
	}
	if _, err := svc.PushSetEvents(ctx, "nope", nil); err == nil {
		t.Fatal("unknown device")
	}
	if err := svc.PushTest(ctx, a.ID); err != nil || sink.count("/a") != 4 {
		t.Fatalf("test message: %v %d", err, sink.count("/a"))
	}
	if err := svc.PushUnsubscribe(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if info, _ := svc.PushInfo(ctx); len(info.Devices) != 1 {
		t.Fatalf("%+v", info.Devices)
	}

	// A phone that deleted its subscription is forgotten when the push service says so.
	sink.mu.Lock()
	sink.status = 410
	sink.mu.Unlock()
	if err := svc.PushTest(ctx, b.ID); err == nil || !isInvalid(err) {
		t.Fatalf("the person is told: %v", err)
	}
	if info, _ := svc.PushInfo(ctx); len(info.Devices) != 0 {
		t.Fatalf("the dead device is dropped: %+v", info.Devices)
	}
	// The keys never leave the panel with the device list.
	if v, _ := svc.PushSubscribe(ctx, newDevice(t, srv, "/d")); v == nil {
		t.Fatal("subscribe after cleanup")
	}
}

func TestPushLimitsDevices(t *testing.T) {
	ctx := context.Background()
	svc := newServersEnv(t).svc
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	for i := 0; i < maxPushDevices; i++ {
		if _, err := svc.PushSubscribe(ctx, newDevice(t, srv, "/"+string(rune('a'+i)))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.PushSubscribe(ctx, newDevice(t, srv, "/extra")); !isInvalid(err) {
		t.Fatalf("the limit: %v", err)
	}
}
