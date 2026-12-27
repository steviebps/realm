package auth

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

// TestOIDCDiscoveryGivesUpWaiting checks that a sign-in waiting for another's
// discovery of an issuer that does not answer ends when its context does.
func TestOIDCDiscoveryGivesUpWaiting(t *testing.T) {
	asked := make(chan struct{})
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		close(asked)
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	p := newProvider(&ProviderConfig{Name: "idp", Type: ProviderOIDC, Issuer: "https://idp.example.com"}, client)
	signIn := func(ctx context.Context) error {
		_, err := p.authURL(ctx, "https://realm.example.com/callback", "state", "verifier", "nonce")
		return err
	}

	first, giveUp := context.WithCancel(context.Background())
	defer giveUp()
	done := make(chan error, 1)
	go func() { done <- signIn(first) }()
	<-asked

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := signIn(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a sign-in while another discovers the issuer = %v, want context.DeadlineExceeded", err)
	}
	giveUp()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("the sign-in that discovers the issuer = %v, want context.Canceled", err)
	}
}
