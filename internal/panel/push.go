package panel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"anypanel2/internal/model"
	"anypanel2/internal/store"
	"anypanel2/internal/webpush"
)

// Notifications on the administrators' phones: an installed web app (or a browser) subscribes through the Web Push API
// and the panel sends it a message for each of the events in model.PushEvents.

const (
	maxPushDevices = 20
	pushTTL        = 24 * time.Hour // how long a push service keeps a message for a phone that is off
	pushTimeout    = 20 * time.Second
	pushContactURL = "https://github.com/1takawa/whitelist-panel" // the VAPID contact when no panel domain is set
)

// PushDeviceView is a device as the API shows it: no keys, no endpoint.
type PushDeviceView struct {
	ID        string     `json:"id"`
	Label     string     `json:"label"`
	Events    []string   `json:"events"`
	CreatedAt time.Time  `json:"createdAt"`
	LastOKAt  *time.Time `json:"lastOkAt,omitempty"`
}

// PushInfo is what the settings page needs: the key the browser subscribes with and the devices already registered.
type PushInfo struct {
	PublicKey string           `json:"publicKey"`
	Devices   []PushDeviceView `json:"devices"`
}

// PushSubscribeInput is a browser's subscription with the events it wants.
type PushSubscribeInput struct {
	Endpoint string   `json:"endpoint"`
	P256dh   string   `json:"p256dh"`
	Auth     string   `json:"auth"`
	Label    string   `json:"label"`
	Events   []string `json:"events"` // nil = all of them
}

func pushDeviceID(endpoint string) string {
	sum := sha256.Sum256([]byte(endpoint))
	return hex.EncodeToString(sum[:8])
}

func viewDevice(d model.PushDevice) PushDeviceView {
	return PushDeviceView{ID: d.ID, Label: d.Label, Events: slices.Clone(d.Events), CreatedAt: d.CreatedAt, LastOKAt: d.LastOKAt}
}

func normalizePushEvents(ev []string) ([]string, error) {
	out := []string{}
	for _, e := range model.PushEvents { // keeps the order of the list and drops repeats
		if slices.Contains(ev, e) {
			out = append(out, e)
		}
	}
	for _, e := range ev {
		if !slices.Contains(model.PushEvents, e) {
			return nil, invalid("unknown notification kind %q", e)
		}
	}
	return out, nil
}

// secretsWithPushKeys returns the secrets document with the VAPID keys present, making them when this is the first
// use. The caller holds secretsMu.
func (s *Service) secretsWithPushKeys(ctx context.Context) (*model.Secrets, error) {
	sec, err := s.Store.GetSecrets(ctx)
	if err != nil {
		return nil, err
	}
	if sec.PushPrivateKey != "" && sec.PushPublicKey != "" {
		return sec, nil
	}
	k, err := webpush.GenerateKeys()
	if err != nil {
		return nil, err
	}
	sec.PushPrivateKey, sec.PushPublicKey = k.Private, k.Public
	return sec, s.Store.PutSecrets(ctx, *sec)
}

// PushInfo returns the public key and the registered devices.
func (s *Service) PushInfo(ctx context.Context) (*PushInfo, error) {
	s.secretsMu.Lock()
	defer s.secretsMu.Unlock()
	sec, err := s.secretsWithPushKeys(ctx)
	if err != nil {
		return nil, err
	}
	info := &PushInfo{PublicKey: sec.PushPublicKey, Devices: []PushDeviceView{}}
	for _, d := range sec.PushDevices {
		info.Devices = append(info.Devices, viewDevice(d))
	}
	return info, nil
}

// PushSubscribe registers a device, or refreshes it when the same endpoint subscribed before.
func (s *Service) PushSubscribe(ctx context.Context, in PushSubscribeInput) (*PushDeviceView, error) {
	sub := webpush.Subscription{Endpoint: strings.TrimSpace(in.Endpoint), P256dh: strings.TrimSpace(in.P256dh), Auth: strings.TrimSpace(in.Auth)}
	if err := sub.Valid(); err != nil {
		return nil, invalid("%v", err)
	}
	events := model.PushEvents
	if in.Events != nil {
		var err error
		if events, err = normalizePushEvents(in.Events); err != nil {
			return nil, err
		}
	}
	label := strings.TrimSpace(in.Label)
	if r := []rune(label); len(r) > 40 {
		label = string(r[:40])
	}
	s.secretsMu.Lock()
	defer s.secretsMu.Unlock()
	sec, err := s.secretsWithPushKeys(ctx)
	if err != nil {
		return nil, err
	}
	id := pushDeviceID(sub.Endpoint)
	d := model.PushDevice{ID: id, Label: label, Endpoint: sub.Endpoint, P256dh: sub.P256dh, Auth: sub.Auth, Events: slices.Clone(events), CreatedAt: s.Now().UTC()}
	if i := slices.IndexFunc(sec.PushDevices, func(x model.PushDevice) bool { return x.ID == id }); i >= 0 {
		d.CreatedAt, d.LastOKAt = sec.PushDevices[i].CreatedAt, sec.PushDevices[i].LastOKAt
		if in.Events == nil {
			d.Events = sec.PushDevices[i].Events // a repeated subscribe keeps what the person chose
		}
		if label == "" {
			d.Label = sec.PushDevices[i].Label
		}
		sec.PushDevices[i] = d
	} else {
		if len(sec.PushDevices) >= maxPushDevices {
			return nil, invalid("at most %d devices can receive notifications: remove one first", maxPushDevices)
		}
		sec.PushDevices = append(sec.PushDevices, d)
	}
	if err := s.Store.PutSecrets(ctx, *sec); err != nil {
		return nil, err
	}
	v := viewDevice(d)
	return &v, nil
}

func (s *Service) editPushDevices(ctx context.Context, id string, f func(sec *model.Secrets, i int)) error {
	s.secretsMu.Lock()
	defer s.secretsMu.Unlock()
	sec, err := s.Store.GetSecrets(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(sec.PushDevices, func(d model.PushDevice) bool { return d.ID == id })
	if i < 0 {
		return store.ErrNotFound
	}
	f(sec, i)
	return s.Store.PutSecrets(ctx, *sec)
}

// PushUnsubscribe forgets a device.
func (s *Service) PushUnsubscribe(ctx context.Context, id string) error {
	return s.editPushDevices(ctx, id, func(sec *model.Secrets, i int) {
		sec.PushDevices = slices.Delete(sec.PushDevices, i, i+1)
	})
}

// PushSetEvents changes which events a device receives.
func (s *Service) PushSetEvents(ctx context.Context, id string, events []string) (*PushDeviceView, error) {
	ev, err := normalizePushEvents(events)
	if err != nil {
		return nil, err
	}
	var out PushDeviceView
	err = s.editPushDevices(ctx, id, func(sec *model.Secrets, i int) {
		sec.PushDevices[i].Events = ev
		out = viewDevice(sec.PushDevices[i])
	})
	return &out, err
}

type pushMessage struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	URL   string `json:"url"`
	Tag   string `json:"tag"`
}

// pushSender builds the sender from the stored keys; the contact is the panel's own address.
func (s *Service) pushSender(ctx context.Context, sec *model.Secrets) *webpush.Sender {
	subject := pushContactURL
	if set, err := s.settings(ctx); err == nil && set.PanelDomain != "" {
		subject = "https://" + set.PanelDomain
	}
	c := s.PushHTTP
	if c == nil {
		c = &http.Client{Timeout: pushTimeout}
	}
	return &webpush.Sender{Keys: webpush.Keys{Private: sec.PushPrivateKey, Public: sec.PushPublicKey}, Subject: subject, Client: c, Now: s.Now}
}

// PushTest sends a test message to one device and tells the person why it failed, if it did.
func (s *Service) PushTest(ctx context.Context, id string) error {
	s.secretsMu.Lock()
	sec, err := s.secretsWithPushKeys(ctx)
	s.secretsMu.Unlock()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(sec.PushDevices, func(d model.PushDevice) bool { return d.ID == id })
	if i < 0 {
		return store.ErrNotFound
	}
	err = s.pushTo(ctx, sec, sec.PushDevices[i], pushMessage{Title: "Whitelist Panel", Body: "Уведомления работают.", URL: "/", Tag: "test"})
	if err != nil {
		return invalid("%v", err)
	}
	return nil
}

// pushTo sends one message and records the outcome: a device that the push service no longer knows is forgotten.
func (s *Service) pushTo(ctx context.Context, sec *model.Secrets, d model.PushDevice, m pushMessage) error {
	payload, _ := json.Marshal(m)
	cctx, cancel := context.WithTimeout(ctx, pushTimeout)
	defer cancel()
	err := s.pushSender(ctx, sec).Send(cctx, webpush.Subscription{Endpoint: d.Endpoint, P256dh: d.P256dh, Auth: d.Auth}, payload, pushTTL)
	var gone webpush.Gone
	switch {
	case err == nil:
		now := s.Now().UTC()
		_ = s.editPushDevices(context.WithoutCancel(ctx), d.ID, func(sec *model.Secrets, i int) { sec.PushDevices[i].LastOKAt = &now })
	case errors.As(err, &gone):
		_ = s.PushUnsubscribe(context.WithoutCancel(ctx), d.ID)
		return fmt.Errorf("the device has removed the subscription (%d); enable notifications on it again", gone.Status)
	}
	return err
}

// pushEvent tells every device that asked for this kind of event, in the background; it never delays the caller.
func (s *Service) pushEvent(kind string, m pushMessage) {
	s.tgWG.Add(1)
	go func() {
		defer s.tgWG.Done()
		ctx := context.Background()
		sec, err := s.Store.GetSecrets(ctx)
		if err != nil || sec.PushPrivateKey == "" {
			return // nobody has subscribed yet
		}
		for _, d := range sec.PushDevices {
			if !slices.Contains(d.Events, kind) {
				continue
			}
			if err := s.pushTo(ctx, sec, d, m); err != nil && s.Log != nil {
				s.Log.Warn("push notification failed", "device", d.Label, "err", err)
			}
		}
	}()
}

// pushClientCreated is called after a client was created.
func (s *Service) pushClientCreated(c model.Client) {
	if c.Trial {
		s.pushEvent(model.PushNewTrial, pushMessage{Title: "Новая пробная подписка", Body: c.Email, URL: "/clients", Tag: "trial:" + c.ID})
		return
	}
	s.pushEvent(model.PushNewUser, pushMessage{Title: "Новый пользователь", Body: c.Email, URL: "/clients", Tag: "user:" + c.ID})
}

// pushPaid is called after a payment was applied; renewal tells a repeated payment from the first one.
func (s *Service) pushPaid(c model.Client, days int, renewal bool) {
	title := "Новая платная подписка"
	if renewal {
		title = "Продление подписки"
	}
	body := fmt.Sprintf("%s, +%d дн.", c.Email, days)
	if c.ExpiryAt != nil {
		body += ", до " + c.ExpiryAt.In(moscow).Format("02.01.2006")
	}
	s.pushEvent(model.PushPaid, pushMessage{Title: title, Body: body, URL: "/clients", Tag: fmt.Sprintf("paid:%s:%d", c.ID, s.Now().Unix())})
}
