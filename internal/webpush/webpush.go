// Package webpush sends Web Push messages (RFC 8030) to browsers and installed web apps: the payload is encrypted as
// RFC 8291 describes (aes128gcm, RFC 8188) and the request is signed with VAPID (RFC 8292).
package webpush

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var b64 = base64.RawURLEncoding

// Keys is the VAPID key pair that identifies this panel to the push services. Both values are URL-safe base64 without
// padding: Private is the 32-byte scalar, Public the 65-byte uncompressed point (what the browser's subscribe call takes).
type Keys struct {
	Private string `json:"private"`
	Public  string `json:"public"`
}

// GenerateKeys makes a new VAPID key pair.
func GenerateKeys() (Keys, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return Keys{}, err
	}
	ek, err := k.ECDH()
	if err != nil {
		return Keys{}, err
	}
	return Keys{Private: b64.EncodeToString(k.D.FillBytes(make([]byte, 32))), Public: b64.EncodeToString(ek.PublicKey().Bytes())}, nil
}

// Subscription is what a browser hands over when the user allows notifications.
type Subscription struct {
	Endpoint string `json:"endpoint"`
	P256dh   string `json:"p256dh"` // the browser's public key, base64url
	Auth     string `json:"auth"`   // the browser's 16-byte secret, base64url
}

// Valid reports whether the subscription can be used and points at an https endpoint.
func (s Subscription) Valid() error {
	u, err := url.Parse(s.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("endpoint must be an https address")
	}
	pub, err := b64.DecodeString(strings.TrimRight(s.P256dh, "="))
	if err != nil || len(pub) != 65 {
		return errors.New("p256dh must be a 65-byte public key")
	}
	if _, err := ecdh.P256().NewPublicKey(pub); err != nil {
		return errors.New("p256dh is not a valid P-256 key")
	}
	auth, err := b64.DecodeString(strings.TrimRight(s.Auth, "="))
	if err != nil || len(auth) != 16 {
		return errors.New("auth must be 16 bytes")
	}
	return nil
}

// Gone is returned by Send when the push service says the subscription no longer exists: it should be forgotten.
type Gone struct{ Status int }

func (g Gone) Error() string { return fmt.Sprintf("subscription is gone (HTTP %d)", g.Status) }

// Sender delivers messages. The zero value is not usable: set Keys and Subject.
type Sender struct {
	Keys    Keys
	Subject string // "mailto:…" or an https address of the operator, required by the push services
	Client  *http.Client
	Now     func() time.Time
	// random is the source of the per-message salt; tests replace it to reproduce the RFC's example.
	random func(n int) []byte
}

func (s *Sender) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Sender) rnd(n int) []byte {
	if s.random != nil {
		return s.random(n)
	}
	b := make([]byte, n)
	_, _ = io.ReadFull(rand.Reader, b)
	return b
}

// Send encrypts payload for the subscription and posts it. ttl is how long the push service may keep the message while
// the device is offline.
func (s *Sender) Send(ctx context.Context, sub Subscription, payload []byte, ttl time.Duration) error {
	if err := sub.Valid(); err != nil {
		return err
	}
	body, err := s.encrypt(sub, payload, nil)
	if err != nil {
		return err
	}
	jwt, err := s.vapidJWT(sub.Endpoint)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.Endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", fmt.Sprint(int(ttl.Seconds())))
	req.Header.Set("Urgency", "high")
	req.Header.Set("Authorization", "vapid t="+jwt+", k="+s.Keys.Public)
	c := s.Client
	if c == nil {
		c = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return Gone{Status: resp.StatusCode}
	default:
		return fmt.Errorf("push service answered HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
}

// encrypt builds the aes128gcm body of RFC 8291. asKey, when set, is the sender's one-time private key (tests only).
func (s *Sender) encrypt(sub Subscription, payload []byte, asKey *ecdh.PrivateKey) ([]byte, error) {
	if len(payload) > 3993 { // a push service accepts 4096 bytes in all; the header and the tag take the rest
		return nil, errors.New("payload is too large")
	}
	uaPubRaw, err := b64.DecodeString(strings.TrimRight(sub.P256dh, "="))
	if err != nil {
		return nil, err
	}
	auth, err := b64.DecodeString(strings.TrimRight(sub.Auth, "="))
	if err != nil {
		return nil, err
	}
	curve := ecdh.P256()
	uaPub, err := curve.NewPublicKey(uaPubRaw)
	if err != nil {
		return nil, err
	}
	if asKey == nil {
		if asKey, err = curve.GenerateKey(rand.Reader); err != nil {
			return nil, err
		}
	}
	shared, err := asKey.ECDH(uaPub)
	if err != nil {
		return nil, err
	}
	asPub := asKey.PublicKey().Bytes()
	salt := s.rnd(16)

	// ikm = HKDF(auth, ecdh, "WebPush: info" 0x00 ua_public as_public, 32)
	info := append([]byte("WebPush: info\x00"), uaPubRaw...)
	info = append(info, asPub...)
	ikm, err := hkdf.Key(sha256.New, shared, auth, string(info), 32)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain := append(append([]byte{}, payload...), 0x02) // 0x02 marks the last record
	sealed := gcm.Seal(nil, nonce, plain, nil)

	hdr := make([]byte, 0, 21+len(asPub))
	hdr = append(hdr, salt...)
	hdr = binary.BigEndian.AppendUint32(hdr, 4096) // record size
	hdr = append(hdr, byte(len(asPub)))
	hdr = append(hdr, asPub...)
	return append(hdr, sealed...), nil
}

// vapidJWT signs the claim the push service checks: who we are (aud is the service's origin) and for how long.
func (s *Sender) vapidJWT(endpoint string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	d, err := b64.DecodeString(s.Keys.Private)
	if err != nil || len(d) != 32 {
		return "", errors.New("the VAPID private key is damaged")
	}
	pubRaw, err := b64.DecodeString(s.Keys.Public)
	if err != nil || len(pubRaw) != 65 {
		return "", errors.New("the VAPID public key is damaged")
	}
	priv := &ecdsa.PrivateKey{D: new(big.Int).SetBytes(d)}
	priv.Curve = elliptic.P256()
	priv.PublicKey.X, priv.PublicKey.Y = new(big.Int).SetBytes(pubRaw[1:33]), new(big.Int).SetBytes(pubRaw[33:])
	claims, _ := json.Marshal(map[string]any{
		"aud": u.Scheme + "://" + u.Host,
		"exp": s.now().Add(12 * time.Hour).Unix(),
		"sub": s.Subject,
	})
	head := b64.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + b64.EncodeToString(claims)
	sum := sha256.Sum256([]byte(head))
	r, ss, err := ecdsa.Sign(rand.Reader, priv, sum[:])
	if err != nil {
		return "", err
	}
	sig := append(r.FillBytes(make([]byte, 32)), ss.FillBytes(make([]byte, 32))...)
	return head + "." + b64.EncodeToString(sig), nil
}
