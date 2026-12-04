package webpush

import (
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func unb64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := b64.DecodeString(strings.Join(strings.Fields(s), ""))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The example of RFC 8291 section 5 and appendix A: the same inputs must give the same bytes.
func TestEncryptMatchesTheRFCExample(t *testing.T) {
	asPriv, err := ecdh.P256().NewPrivateKey(unb64(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	salt := unb64(t, "DGv6ra1nlYgDCS1FRnbzlw")
	s := &Sender{random: func(n int) []byte { return salt[:n] }}
	sub := Subscription{
		Endpoint: "https://push.example.net/push/JzLQ3raZJfFBR0aqvOMsLrt54w4rJUsV",
		P256dh:   "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4",
		Auth:     "BTBZMqHH6r4Tts7J_aSIgg",
	}
	got, err := s.encrypt(sub, []byte("When I grow up, I want to be a watermelon"), asPriv)
	if err != nil {
		t.Fatal(err)
	}
	want := unb64(t, `DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27ml
   mlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPT
   pK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN`)
	if string(got) != string(want) {
		t.Fatalf("body differs from the RFC example:\n got %x\nwant %x", got, want)
	}
}

func TestSendSignsAndHandlesAnswers(t *testing.T) {
	keys, err := GenerateKeys()
	if err != nil {
		t.Fatal(err)
	}
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	sub := func(endpoint string) Subscription {
		return Subscription{Endpoint: endpoint, P256dh: b64.EncodeToString(ua.PublicKey().Bytes()), Auth: b64.EncodeToString(make([]byte, 16))}
	}
	status := 201
	var seen *http.Request
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r
		w.WriteHeader(status)
	}))
	defer srv.Close()
	now := time.Unix(1_800_000_000, 0)
	s := &Sender{Keys: keys, Subject: "https://panel.example.com", Client: srv.Client(), Now: func() time.Time { return now }}

	if err := s.Send(context.Background(), sub(srv.URL+"/x"), []byte(`{"title":"t"}`), time.Hour); err != nil {
		t.Fatal(err)
	}
	if seen.Header.Get("Content-Encoding") != "aes128gcm" || seen.Header.Get("TTL") != "3600" {
		t.Fatalf("headers: %v", seen.Header)
	}
	// The Authorization header carries a JWT the public key verifies.
	auth := seen.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "vapid t=") || !strings.HasSuffix(auth, ", k="+keys.Public) {
		t.Fatalf("authorization: %s", auth)
	}
	jwt := strings.TrimSuffix(strings.TrimPrefix(auth, "vapid t="), ", k="+keys.Public)
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatal(jwt)
	}
	pub := unb64(t, keys.Public)
	pk := &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(pub[1:33]), Y: new(big.Int).SetBytes(pub[33:])}
	sig := unb64(t, parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if len(sig) != 64 || !ecdsa.Verify(pk, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("the signature does not verify")
	}
	claims := string(unb64(t, parts[1]))
	for _, w := range []string{`"aud":"` + srv.URL + `"`, `"sub":"https://panel.example.com"`, `"exp":1800043200`} {
		if !strings.Contains(claims, w) {
			t.Errorf("claims %s lack %s", claims, w)
		}
	}

	status = 410
	var g Gone
	if err := s.Send(context.Background(), sub(srv.URL+"/x"), []byte("x"), time.Hour); !errors.As(err, &g) || g.Status != 410 {
		t.Fatalf("410 must be Gone: %v", err)
	}
	status = 500
	if err := s.Send(context.Background(), sub(srv.URL+"/x"), []byte("x"), time.Hour); err == nil || errors.As(err, &g) {
		t.Fatalf("500 is a plain error: %v", err)
	}
	if err := s.Send(context.Background(), sub("http://insecure.example/x"), []byte("x"), time.Hour); err == nil {
		t.Fatal("a plain http endpoint is refused")
	}
	if err := (Subscription{Endpoint: "https://a.example/x", P256dh: "AAAA", Auth: "AAAA"}).Valid(); err == nil {
		t.Fatal("short keys are refused")
	}
}
