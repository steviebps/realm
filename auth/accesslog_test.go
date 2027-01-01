package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/steviebps/realm/auth/authtest"
	"github.com/steviebps/realm/pkg/storage"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// startServer starts an Authenticator over strg as a server starts one:
// another replica, or the same one restarted. Its secret is
// authtest.Secret unless cfg names one, and it lists authtest.AdminKey's
// hash unless cfg has providers or hashes: auth needs one or the other.
func startServer(t *testing.T, strg storage.Storage, cfg Config) *Authenticator {
	t.Helper()
	if len(cfg.Providers) == 0 && len(cfg.AdminKeyHashes) == 0 {
		cfg.AdminKeyHashes = []string{authtest.AdminKeyHash}
	}
	withRefs(t, &cfg)
	a, err := New(context.Background(), cfg, strg)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// secrets returns a config whose secret is secret, and whose fallback
// secrets are fallbacks, as references.
func secrets(t *testing.T, secret string, fallbacks ...string) Config {
	t.Helper()
	c := Config{Secret: authtest.Ref(t, secret)}
	for _, f := range fallbacks {
		c.FallbackSecrets = append(c.FallbackSecrets, authtest.Ref(t, f))
	}
	return c
}

// logOf returns the newest page of a's access log.
func logOf(t *testing.T, a *Authenticator) AccessLogPage {
	t.Helper()
	page, err := a.AccessLog().Entries(context.Background(), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	return page
}

func kinds(page AccessLogPage) []string {
	var out []string
	for _, e := range page.Entries {
		k := string(e.Kind)
		if e.Reason != "" {
			k += ":" + e.Reason
		}
		out = append(out, k)
	}
	return out
}

func refreshed(t *testing.T, a *Authenticator) *AccessLog {
	t.Helper()
	l := a.AccessLog()
	if err := l.refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	return l
}

// storedBody returns the body of the entry stored at seq, as stored.
func storedBody(t *testing.T, strg storage.Storage, seq uint64) []byte {
	t.Helper()
	e, err := strg.Get(context.Background(), entryKey(seq))
	if err != nil {
		t.Fatal(err)
	}
	var r struct {
		Body json.RawMessage `json:"body"`
	}
	if err := json.Unmarshal(e.Value, &r); err != nil {
		t.Fatal(err)
	}
	return r.Body
}

// writeEntry stores e at e.Seq, signed with the key derived from the
// server secret secret (unsigned when it is empty), and points the log's
// head at it: what someone who can write the storage can do, holding that
// secret or none.
func writeEntry(t *testing.T, strg storage.Storage, e Entry, secret string) {
	t.Helper()
	ctx := context.Background()
	if e.Seq > 1 && e.Prev == "" {
		e.Prev = hashBody(storedBody(t, strg, e.Seq-1))
	}
	var s *logSigner
	if secret != "" {
		var err error
		if s, err = deriveSigner(secret); err != nil {
			t.Fatal(err)
		}
		e.SignedBy = s.id
	}
	body, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	rec := []byte(`{"body":` + string(body) + `}`)
	if s != nil {
		if rec, err = s.record(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := strg.Put(ctx, storage.StorageEntry{Key: entryKey(e.Seq), Value: rec}); err != nil {
		t.Fatal(err)
	}
	writeHead(t, strg, logHead{Seq: e.Seq, Hash: hashBody(body)})
}

// writeHead stores head as the log's head.
func writeHead(t *testing.T, strg storage.Storage, head logHead) {
	t.Helper()
	b, err := json.Marshal(head)
	if err != nil {
		t.Fatal(err)
	}
	if err := strg.Put(context.Background(), storage.StorageEntry{Key: accessKey, Value: b}); err != nil {
		t.Fatal(err)
	}
}

// plantedSecret and plantedToken belong to planted, a key someone wrote
// into storage.
const (
	plantedSecret = "5ec7e75ec7e75ec7e75ec7e75ec7e75ec7e75ec7e75ec7e75ec7e75ec7e75ec7"
	plantedToken  = KeyPrefix + "feedfacefeedface_" + plantedSecret
)

var planted = Key{ID: "feedfacefeedface", Name: "planted", Access: AccessWrite, Path: "/", CreatedBy: "attacker", Hash: hashSecret(plantedSecret)}

func TestAccessLogRecordsChanges(t *testing.T) {
	ctx := context.Background()
	strg := newStorage(t)
	cfg := Config{}
	a := startServer(t, strg, cfg)

	k1, token1, err := a.Keys().Create(ctx, NewKeyRequest{Name: "sdk", Access: AccessRead, Path: "/prod/"}, "admin@example.com")
	if err != nil {
		t.Fatal(err)
	}
	_, token2, err := a.Keys().Create(ctx, NewKeyRequest{Name: "ci", Access: AccessWrite}, "key:admin ("+authtest.AdminKeyID+")")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Keys().Revoke(ctx, k1.ID, "admin@example.com"); err != nil {
		t.Fatal(err)
	}

	page := logOf(t, a)
	if got, want := kinds(page), []string{"keyRevoked", "keyCreated", "keyCreated", "configLoaded"}; !slices.Equal(got, want) {
		t.Fatalf("entries = %v, want %v (newest first)", got, want)
	}
	var actors []string
	for i, e := range page.Entries {
		actors = append(actors, e.Actor)
		if e.Seq != uint64(4-i) || e.SignedBy == "" || (e.Seq > 1) != (e.Prev != "") {
			t.Errorf("entry %d = seq %d, signed by %q, prev %q", i, e.Seq, e.SignedBy, e.Prev)
		}
	}
	if want := []string{"admin@example.com", "key:admin (" + authtest.AdminKeyID + ")", "admin@example.com", "config"}; !slices.Equal(actors, want) {
		t.Errorf("actors = %v, want %v", actors, want)
	}
	if e := page.Entries[0]; e.Key == nil || e.Key.ID != k1.ID || e.Key.Name != "sdk" {
		t.Errorf("revocation = %+v, want it to name the key revoked", e.Key)
	}
	if page.SigningKey != authtest.SecretSigningKey || page.AwaitingConfirmation || page.Problem != nil || page.Newest.Seq != 4 || page.Newest.Hash == "" {
		t.Errorf("page = signing key %q, awaiting confirmation %v, problem %v, newest %+v", page.SigningKey, page.AwaitingConfirmation, page.Problem, page.Newest)
	}

	// Neither the log's API nor its storage shows a secret, and the API
	// shows no key's hash.
	shown, _ := json.Marshal(page.Entries)
	for _, secret := range []string{`"hash"`, token1[len(token1)-20:], token2[len(token2)-20:]} {
		if strings.Contains(string(shown), secret) {
			t.Errorf("the log's page shows %q: %s", secret, shown)
		}
	}
	for seq := uint64(1); seq <= 4; seq++ {
		body := string(storedBody(t, strg, seq))
		for _, secret := range []string{authtest.Secret, authtest.AdminKey, authtest.AdminKeyHash[len("sha256:"):]} {
			if strings.Contains(body, secret) {
				t.Errorf("entry %d holds a secret, or the admin key's hash: %s", seq, body)
			}
		}
	}

	// Another replica, or this one restarted, has the log's keys, and
	// records the same config once.
	b := startServer(t, strg, cfg)
	if _, err := b.Keys().Verify(ctx, token2); err != nil {
		t.Errorf("a key created on another server: %v", err)
	}
	if _, err := b.Keys().Verify(ctx, token1); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("a key revoked on another server: %v, want ErrInvalidKey", err)
	}
	if n := logOf(t, b).Newest.Seq; n != 4 {
		t.Errorf("after a restart the newest entry is %d, want 4: an unchanged config is recorded once", n)
	}

	// A changed config is recorded.
	changed := cfg
	changed.Access.Viewers = Grants{{Emails: []string{"viewer@example.com"}}}
	page = logOf(t, startServer(t, strg, changed))
	e := page.Entries[0]
	if e.Kind != EntryConfigLoaded || e.Seq != 5 || e.Config == nil || len(e.Config.Access.Viewers) != 1 ||
		!slices.Equal(e.Config.AdminKeys, []string{authtest.AdminKeyID}) || e.Config.SigningKey != authtest.SecretSigningKey ||
		e.Config.FallbackSigningKeys != nil || e.SignedBy != authtest.SecretSigningKey {
		t.Errorf("newest entry = %+v (config %+v), want the changed config, with its keys' fingerprints", e, e.Config)
	}
}

// TestSecretKnownAnswer holds realm to the signing key it derives from a
// secret, whose fingerprint was computed apart from realm (HKDF with
// OpenSSL, P-256 by hand): a change to how realm derives its keys would
// break every install's access log, and sign everyone out.
func TestSecretKnownAnswer(t *testing.T) {
	a := startServer(t, newStorage(t), secrets(t, authtest.Secret))
	page := logOf(t, a)
	e := page.Entries[0]
	if page.SigningKey != "3cce23b45a231628" || e.SignedBy != "3cce23b45a231628" || e.Config.SigningKey != "3cce23b45a231628" {
		t.Errorf("signing key = %q, config entry signed by %q, recording %q; want 3cce23b45a231628", page.SigningKey, e.SignedBy, e.Config.SigningKey)
	}
}

func TestAccessLogTampering(t *testing.T) {
	ctx := context.Background()
	other := authtest.NewSecret(t)
	cfg := Config{}

	// Each case starts from a log of a config loaded (1) and two keys
	// created (2, 3).
	tests := []struct {
		name   string
		tamper func(t *testing.T, strg storage.Storage)
		reason string
		seq    uint64
		// kept is which of the two keys a server started after the change
		// accepts: those of the entries before the one at fault.
		kept int
		// read reports whether a running server had read the entry at
		// fault before the change, and so keeps the state it read.
		read bool
	}{
		{"an entry changed", func(t *testing.T, strg storage.Storage) {
			body := strings.Replace(string(storedBody(t, strg, 3)), `"access":"write"`, `"access":"read"`, 1)
			sig := recordSig(t, strg, 3)
			rec := `{"body":` + body + `,"sig":"` + sig + `"}`
			if err := strg.Put(ctx, storage.StorageEntry{Key: entryKey(3), Value: []byte(rec)}); err != nil {
				t.Fatal(err)
			}
		}, "signature", 3, 1, true},
		{"an entry deleted", func(t *testing.T, strg storage.Storage) {
			if err := strg.Delete(ctx, entryKey(2)); err != nil {
				t.Fatal(err)
			}
		}, "chain", 2, 0, true},
		{"an unsigned entry added", func(t *testing.T, strg storage.Storage) {
			writeEntry(t, strg, Entry{Seq: 4, Time: time.Now(), Actor: "attacker", Kind: EntryKeyCreated, Key: &planted}, "")
		}, "signature", 4, 2, false},
		{"an entry signed by another key", func(t *testing.T, strg storage.Storage) {
			writeEntry(t, strg, Entry{Seq: 4, Time: time.Now(), Actor: "attacker", Kind: EntryKeyCreated, Key: &planted}, other)
		}, "signature", 4, 2, false},
		{"an entry out of place", func(t *testing.T, strg storage.Storage) {
			rec, err := strg.Get(ctx, entryKey(3))
			if err != nil {
				t.Fatal(err)
			}
			if err := strg.Put(ctx, storage.StorageEntry{Key: entryKey(4), Value: rec.Value}); err != nil {
				t.Fatal(err)
			}
			writeHead(t, strg, logHead{Seq: 4, Hash: hashBody(storedBody(t, strg, 3))})
		}, "chain", 4, 2, false},
		{"a signed checkpoint without its state", func(t *testing.T, strg storage.Storage) {
			writeEntry(t, strg, Entry{Seq: 4, Time: time.Now(), Actor: actorRealm, Kind: EntryCheckpoint}, authtest.Secret)
			writeHead(t, strg, logHead{Seq: 4, Hash: hashBody(storedBody(t, strg, 4)), Checkpoint: 4})
		}, "chain", 4, 2, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			strg := newStorage(t)
			running := startServer(t, strg, cfg)
			var tokens []string
			for _, req := range []NewKeyRequest{{Name: "sdk", Access: AccessRead}, {Name: "ci", Access: AccessWrite}} {
				_, token, err := running.Keys().Create(ctx, req, "admin@example.com")
				if err != nil {
					t.Fatal(err)
				}
				tokens = append(tokens, token)
			}
			tt.tamper(t, strg)

			check := func(t *testing.T, a *Authenticator, problem bool, kept int) {
				l := refreshed(t, a)
				p := l.Problem()
				switch {
				case !problem && p != nil:
					t.Errorf("Problem = %+v, want none", p)
				case problem && (p == nil || p.Reason != tt.reason || p.Seq != tt.seq || p.Message == ""):
					t.Errorf("Problem = %+v, want %s at entry %d", p, tt.reason, tt.seq)
				}
				for i, token := range tokens {
					if _, err := a.Keys().Verify(ctx, token); (err == nil) != (i < kept) {
						t.Errorf("key %d: Verify = %v, want it accepted: %v", i, err, i < kept)
					}
				}
				if _, err := a.Keys().Verify(ctx, plantedToken); err == nil {
					t.Error("the planted key is accepted")
				}
				if !problem {
					return
				}
				if _, _, err := a.Keys().Create(ctx, NewKeyRequest{Name: "x", Access: AccessRead}, "admin@example.com"); !errors.Is(err, ErrAccessChangesRefused) {
					t.Errorf("Create = %v, want ErrAccessChangesRefused", err)
				}
				if err := a.Keys().Revoke(ctx, "anything", "admin@example.com"); !errors.Is(err, ErrAccessChangesRefused) {
					t.Errorf("Revoke = %v, want ErrAccessChangesRefused", err)
				}
			}
			t.Run("a running server", func(t *testing.T) {
				if tt.read {
					// it read the entry before the change, and keeps it
					check(t, running, false, 2)
				} else {
					check(t, running, true, tt.kept)
				}
			})
			t.Run("a server started after", func(t *testing.T) {
				check(t, startServer(t, strg, cfg), true, tt.kept)
			})
		})
	}
}

func recordSig(t *testing.T, strg storage.Storage, seq uint64) string {
	t.Helper()
	e, err := strg.Get(context.Background(), entryKey(seq))
	if err != nil {
		t.Fatal(err)
	}
	var r struct {
		Sig string `json:"sig"`
	}
	if err := json.Unmarshal(e.Value, &r); err != nil {
		t.Fatal(err)
	}
	return r.Sig
}

func TestAccessLogFailureMetric(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	prev := otel.GetMeterProvider()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	t.Cleanup(func() { otel.SetMeterProvider(prev) })

	strg := newStorage(t)
	startServer(t, strg, Config{})
	writeEntry(t, strg, Entry{Seq: 2, Time: time.Now(), Actor: "attacker", Kind: EntryKeyCreated, Key: &planted}, "")
	a := startServer(t, strg, Config{})
	// the same problem, seen again, is counted once
	refreshed(t, a)

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "realm.access.log.failures" {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				reason, _ := dp.Attributes.Value("reason")
				got[reason.AsString()] += dp.Value
			}
		}
	}
	if len(got) != 1 || got["signature"] != 1 {
		t.Errorf("realm.access.log.failures = %v, want one signature failure", got)
	}
}

func TestAccessLogRepair(t *testing.T) {
	ctx := context.Background()
	cfg := Config{}
	strg := newStorage(t)
	a := startServer(t, strg, cfg)
	_, token, err := a.Keys().Create(ctx, NewKeyRequest{Name: "sdk", Access: AccessRead}, "admin@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.AccessLog().Repair(ctx, "admin@example.com"); !errors.Is(err, ErrNothingToRepair) {
		t.Errorf("Repair of a good log = %v, want ErrNothingToRepair", err)
	}

	writeEntry(t, strg, Entry{Seq: 3, Time: time.Now(), Actor: "attacker", Kind: EntryKeyCreated, Key: &planted}, "")
	b := startServer(t, strg, cfg)
	if p := refreshed(t, a).Problem(); p == nil {
		t.Fatal("a running server misses the unsigned entry")
	}
	e, err := b.AccessLog().Repair(ctx, "admin@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if e.Kind != EntryCheckpoint || e.Reason != CheckpointRepaired || e.Seq != 4 || e.Actor != "admin@example.com" ||
		!slices.Equal(e.Discarded, []uint64{3}) || e.State == nil || len(e.State.Keys) != 1 {
		t.Errorf("repair = %+v, want a checkpoint of the one good key, discarding entry 3", e)
	}

	// Both servers, and those started later, are past the problem.
	for name, srv := range map[string]*Authenticator{"repairing": b, "running": a, "started after": startServer(t, strg, cfg)} {
		if p := refreshed(t, srv).Problem(); p != nil {
			t.Errorf("%s server: Problem = %+v after the repair", name, p)
		}
		if _, err := srv.Keys().Verify(ctx, token); err != nil {
			t.Errorf("%s server: the good key: %v", name, err)
		}
		if _, err := srv.Keys().Verify(ctx, plantedToken); err == nil {
			t.Errorf("%s server accepts the planted key", name)
		}
	}
	if _, _, err := b.Keys().Create(ctx, NewKeyRequest{Name: "after", Access: AccessRead}, "admin@example.com"); err != nil {
		t.Errorf("Create after the repair: %v", err)
	}
}

func TestAccessLogRollback(t *testing.T) {
	ctx := context.Background()
	cfg := Config{}
	strg := newStorage(t)
	a := startServer(t, strg, cfg)
	key, token, err := a.Keys().Create(ctx, NewKeyRequest{Name: "leaked", Access: AccessWrite}, "admin@example.com")
	if err != nil {
		t.Fatal(err)
	}
	// someone copies the log, the key is revoked, and the copy is restored
	saved := map[string][]byte{}
	for _, k := range []string{accessKey, entryKey(1), entryKey(2)} {
		e, err := strg.Get(ctx, k)
		if err != nil {
			t.Fatal(err)
		}
		saved[k] = e.Value
	}
	if err := a.Keys().Revoke(ctx, key.ID, "admin@example.com"); err != nil {
		t.Fatal(err)
	}
	for k, v := range saved {
		if err := strg.Put(ctx, storage.StorageEntry{Key: k, Value: v}); err != nil {
			t.Fatal(err)
		}
	}
	if err := strg.Delete(ctx, entryKey(3)); err != nil {
		t.Fatal(err)
	}

	// A running server catches it, and keeps the revocation.
	if p := refreshed(t, a).Problem(); p == nil || p.Reason != "rollback" || p.Seq != 3 {
		t.Errorf("Problem = %+v, want a rollback from entry 3", p)
	}
	if _, err := a.Keys().Verify(ctx, token); err == nil {
		t.Error("a running server accepts the revoked key again")
	}
	if _, _, err := a.Keys().Create(ctx, NewKeyRequest{Name: "x", Access: AccessRead}, "admin@example.com"); !errors.Is(err, ErrAccessChangesRefused) {
		t.Errorf("Create after a rollback = %v, want ErrAccessChangesRefused", err)
	}

	// A server started after cannot tell: phase 2 of the design catches it.
	b := startServer(t, strg, cfg)
	if p := b.AccessLog().Problem(); p != nil {
		t.Errorf("a server started after: Problem = %+v", p)
	}
	if _, err := b.Keys().Verify(ctx, token); err != nil {
		t.Errorf("a server started after the rollback refuses the restored key: %v", err)
	}
}

// TestAccessLogDamagedHead changes the log's head, which is not signed, and
// none of its entries: no entry may stop counting, the revocation the log
// ends with least of all, and a repair clears it.
func TestAccessLogDamagedHead(t *testing.T) {
	ctx := context.Background()
	cfg := Config{}
	create := NewKeyRequest{Name: "x", Access: AccessRead}
	wrong := hashBody([]byte("no entry of the log"))
	marshal := func(head logHead) string {
		b, err := json.Marshal(head)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	// Each case starts from a log of a config loaded (1), two keys created
	// (2, 3), and the first of them revoked (4).
	tests := []struct {
		name   string
		damage func(head logHead) string
	}{
		{"another hash", func(head logHead) string { head.Hash = wrong; return marshal(head) }},
		{"an earlier entry's number", func(head logHead) string { head.Seq = 3; return marshal(head) }},
		{"no entry's number", func(head logHead) string { head.Seq = 0; return marshal(head) }},
		{"not JSON", func(head logHead) string { return marshal(head)[1:] }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			strg := newStorage(t)
			running := startServer(t, strg, cfg)
			revoked, revokedToken, err := running.Keys().Create(ctx, create, "admin@example.com")
			if err != nil {
				t.Fatal(err)
			}
			_, goodToken, err := running.Keys().Create(ctx, create, "admin@example.com")
			if err != nil {
				t.Fatal(err)
			}
			if err := running.Keys().Revoke(ctx, revoked.ID, "admin@example.com"); err != nil {
				t.Fatal(err)
			}
			// it next reads the log once it is repaired
			idle := startServer(t, strg, cfg)

			head, err := running.AccessLog().readHead(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := strg.Put(ctx, storage.StorageEntry{Key: accessKey, Value: []byte(tt.damage(*head))}); err != nil {
				t.Fatal(err)
			}

			checkKeys := func(name string, a *Authenticator) {
				t.Helper()
				if _, err := a.Keys().Verify(ctx, goodToken); err != nil {
					t.Errorf("%s: the good key: %v", name, err)
				}
				if _, err := a.Keys().Verify(ctx, revokedToken); err == nil {
					t.Errorf("%s accepts the revoked key", name)
				}
			}
			checkDamaged := func(name string, a *Authenticator) {
				t.Helper()
				// the same on every read, not only the first
				for range 2 {
					if p := refreshed(t, a).Problem(); p == nil || p.Reason != "chain" || p.Seq != 5 || p.Message == "" {
						t.Errorf("%s: Problem = %+v, want chain at entry 5, after the newest", name, p)
					}
				}
				checkKeys(name, a)
				if page := logOf(t, a); len(page.Entries) != 4 || slices.ContainsFunc(page.Entries, func(e LoggedEntry) bool { return e.Ignored }) {
					t.Errorf("%s: entries = %+v, want all 4, none ignored", name, page.Entries)
				}
				if _, _, err := a.Keys().Create(ctx, create, "admin@example.com"); !errors.Is(err, ErrAccessChangesRefused) {
					t.Errorf("%s: Create = %v, want ErrAccessChangesRefused", name, err)
				}
			}

			started, other := startServer(t, strg, cfg), startServer(t, strg, cfg)
			checkDamaged("a server started after", started)
			checkDamaged("another server started after", other)
			// a running server can't tell it from an older copy restored
			if p := refreshed(t, running).Problem(); p == nil || p.Reason != "rollback" || p.Seq != 4 {
				t.Errorf("a running server: Problem = %+v, want a rollback from entry 4", p)
			}
			checkKeys("a running server", running)

			e, err := started.AccessLog().Repair(ctx, "admin@example.com")
			if err != nil {
				t.Fatal(err)
			}
			if e.Seq != 5 || e.Prev != hashBody(storedBody(t, strg, 4)) || len(e.Discarded) != 0 || e.State == nil || len(e.State.Keys) != 1 {
				t.Errorf("repair = %+v, want a checkpoint of the one good key at entry 5, following entry 4 and discarding none", e)
			}
			for name, a := range map[string]*Authenticator{
				"the repairing server": started, "another server": other, "an idle server": idle,
				"a server started after the repair": startServer(t, strg, cfg),
			} {
				if p := refreshed(t, a).Problem(); p != nil {
					t.Errorf("%s: Problem = %+v after the repair", name, p)
				}
				checkKeys(name, a)
			}
			if _, _, err := other.Keys().Create(ctx, create, "admin@example.com"); err != nil {
				t.Errorf("Create after the repair: %v", err)
			}
		})
	}

	t.Run("of a log that ends with a checkpoint", func(t *testing.T) {
		strg := newStorage(t)
		a := startServer(t, strg, cfg)
		writeEntry(t, strg, Entry{Seq: 2, Time: time.Now(), Actor: "attacker", Kind: EntryKeyCreated, Key: &planted}, "")
		refreshed(t, a)
		if _, err := a.AccessLog().Repair(ctx, "admin@example.com"); err != nil {
			t.Fatal(err)
		}
		writeHead(t, strg, logHead{Seq: 3, Hash: wrong, Checkpoint: 3})
		started := startServer(t, strg, cfg)
		if p := refreshed(t, started).Problem(); p == nil || p.Reason != "chain" || p.Seq != 4 {
			t.Errorf("Problem = %+v, want chain at entry 4", p)
		}
		if _, err := started.AccessLog().Repair(ctx, "admin@example.com"); err != nil {
			t.Fatal(err)
		}
		if p := startServer(t, strg, cfg).AccessLog().Problem(); p != nil {
			t.Errorf("Problem = %+v after the repair", p)
		}
	})
}

// TestAccessLogRotation rotates the server secret as docs/design/auth.md
// says: every server accepts the new secret's key, then signs with it, and
// an admin confirms what the old key signed before it goes.
func TestAccessLogRotation(t *testing.T) {
	ctx := context.Background()
	oldSecret, newSecret := authtest.NewSecret(t), authtest.NewSecret(t)
	strg := newStorage(t)
	a := startServer(t, strg, secrets(t, oldSecret))
	_, token, err := a.Keys().Create(ctx, NewKeyRequest{Name: "sdk", Access: AccessRead}, "admin@example.com")
	if err != nil {
		t.Fatal(err)
	}
	oldKey := logOf(t, a).SigningKey

	// The new secret alone cannot check what the old one's key signed.
	if p := startServer(t, strg, secrets(t, newSecret)).AccessLog().Problem(); p == nil || p.Reason != "signature" || p.Seq != 1 {
		t.Errorf("Problem with only the new secret = %+v, want a signature failure at entry 1", p)
	}

	// 1. Every server accepts the new secret's key, still signing with the
	// old one ...
	rolling := startServer(t, strg, secrets(t, oldSecret, newSecret))
	// 2. ... then signs with the new one, the old one a fallback.
	b := startServer(t, strg, secrets(t, newSecret, oldSecret))
	if p := b.AccessLog().Problem(); p != nil {
		t.Fatalf("Problem while rotating = %+v", p)
	}
	page := logOf(t, b)
	newKey := page.SigningKey
	if slices.Contains(kinds(page), "checkpoint:rotated") {
		t.Errorf("entries = %v: a server adopted the old key's entries by itself", kinds(page))
	}
	if !page.AwaitingConfirmation {
		t.Error("the page does not say entries await confirmation")
	}
	for _, e := range page.Entries {
		if fromOld := e.SignedBy == oldKey; e.Unconfirmed != fromOld || (!fromOld && e.SignedBy != newKey) {
			t.Errorf("entry %d (%s) signed by %q: unconfirmed %v; want entries the old key %q signed unconfirmed", e.Seq, e.Kind, e.SignedBy, e.Unconfirmed, oldKey)
		}
	}
	if e := page.Entries[0]; e.Kind != EntryConfigLoaded || e.SignedBy != newKey || !slices.Equal(e.Config.FallbackSigningKeys, []string{oldKey}) {
		t.Errorf("newest entry = %+v, want the new config, signed with the new key, listing the old one as a fallback", e)
	}
	if p := refreshed(t, rolling).Problem(); p != nil {
		t.Errorf("a server still signing with the old key: Problem = %+v", p)
	}
	if _, _, err := rolling.Keys().Create(ctx, NewKeyRequest{Name: "mid-rotation", Access: AccessRead}, "admin@example.com"); err != nil {
		t.Errorf("Create on a server still signing with the old key: %v", err)
	}

	// Removing the old secret before an admin confirms fails what its key
	// signed.
	early := startServer(t, strg, secrets(t, newSecret))
	if p := early.AccessLog().Problem(); p == nil || p.Reason != "signature" {
		t.Errorf("Problem without the old secret, unconfirmed = %+v, want a signature failure", p)
	}
	if _, err := early.AccessLog().Confirm(ctx, "admin@example.com"); !errors.Is(err, ErrAccessChangesRefused) {
		t.Errorf("Confirm on a log that fails its checks = %v, want ErrAccessChangesRefused", err)
	}

	// 3. An admin confirms them: a checkpoint signed with the new key.
	cp, err := b.AccessLog().Confirm(ctx, "admin@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if cp.Kind != EntryCheckpoint || cp.Reason != CheckpointRotated || cp.Actor != "admin@example.com" || cp.SignedBy != newKey || cp.State == nil || len(cp.State.Keys) != 2 {
		t.Errorf("confirmation = %+v, want a checkpoint of both keys by the admin, signed with the new key", cp)
	}
	if _, err := b.AccessLog().Confirm(ctx, "admin@example.com"); !errors.Is(err, ErrNothingToConfirm) {
		t.Errorf("Confirm again = %v, want ErrNothingToConfirm", err)
	}

	// Then the old secret can go.
	c := startServer(t, strg, secrets(t, newSecret))
	if p := c.AccessLog().Problem(); p != nil {
		t.Errorf("Problem after the old secret is gone = %+v", p)
	}
	if logOf(t, c).AwaitingConfirmation {
		t.Error("entries still await confirmation")
	}
	if _, err := c.Keys().Verify(ctx, token); err != nil {
		t.Errorf("a key created before the rotation: %v", err)
	}
}

// TestAccessLogAfterALeak follows docs/design/auth.md's "After a leak":
// whoever holds the old secret can sign entries of their own, which wait,
// unconfirmed, for an admin to review them.
func TestAccessLogAfterALeak(t *testing.T) {
	ctx := context.Background()
	leaked, newSecret := authtest.NewSecret(t), authtest.NewSecret(t)
	strg := newStorage(t)
	startServer(t, strg, secrets(t, leaked))
	b := startServer(t, strg, secrets(t, newSecret, leaked))

	// someone holding the leaked secret plants a key
	writeEntry(t, strg, Entry{Seq: logOf(t, b).Newest.Seq + 1, Time: time.Now().UTC(), Actor: "attacker", Kind: EntryKeyCreated, Key: &planted}, leaked)
	page := logOf(t, b)
	if e := page.Entries[0]; e.Key == nil || e.Key.ID != planted.ID || !e.Unconfirmed || e.SignedBy == page.SigningKey {
		t.Fatalf("newest entry = %+v, want the planted key, unconfirmed, signed by the leaked secret's key", e)
	}

	// the admin revokes what they don't recognize, then confirms
	if err := b.Keys().Revoke(ctx, planted.ID, "admin@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.AccessLog().Confirm(ctx, "admin@example.com"); err != nil {
		t.Fatal(err)
	}
	c := startServer(t, strg, secrets(t, newSecret))
	if p := c.AccessLog().Problem(); p != nil {
		t.Errorf("Problem once the leaked secret is gone = %+v", p)
	}
	if _, err := c.Keys().Verify(ctx, plantedToken); err == nil {
		t.Error("the planted key is accepted")
	}

	// what the leaked key signs now fails its checks
	writeEntry(t, strg, Entry{Seq: logOf(t, c).Newest.Seq + 1, Time: time.Now().UTC(), Actor: "attacker", Kind: EntryKeyCreated, Key: &planted}, leaked)
	if p := refreshed(t, c).Problem(); p == nil || p.Reason != "signature" {
		t.Errorf("Problem = %+v, want the leaked key's entry refused", p)
	}
}

// TestKeysDocumentIgnored: realm never reads where keys were kept before
// the access log, so writing keys there gives nothing.
func TestKeysDocumentIgnored(t *testing.T) {
	ctx := context.Background()
	strg := newStorage(t)
	doc := `{"feedfacefeedface":{"id":"feedfacefeedface","name":"planted","access":"write","path":"/","hash":"` + planted.Hash + `"}}`
	if err := strg.Put(ctx, storage.StorageEntry{Key: storage.ReservedPrefix + "keys/", Value: []byte(doc)}); err != nil {
		t.Fatal(err)
	}
	if _, err := startServer(t, strg, Config{}).Keys().Verify(ctx, plantedToken); err == nil {
		t.Error("a key of the keys document is accepted")
	}
}

func TestAccessLogCheckpoints(t *testing.T) {
	defer func(n uint64) { checkpointEvery = n }(checkpointEvery)
	checkpointEvery = 3
	ctx := context.Background()
	cfg := Config{}
	strg := newStorage(t)
	a := startServer(t, strg, cfg)
	var tokens []string
	for i := range 5 {
		_, token, err := a.Keys().Create(ctx, NewKeyRequest{Name: "k" + strconv.Itoa(i), Access: AccessRead}, "admin@example.com")
		if err != nil {
			t.Fatal(err)
		}
		tokens = append(tokens, token)
	}
	var head logHead
	if _, err := storage.ReadJSON(ctx, strg, accessKey, &head); err != nil || head.Checkpoint < 4 {
		t.Fatalf("head = %+v, %v, want a checkpoint past entry 3", head, err)
	}
	// A server starts from the newest checkpoint: the entries before it
	// are not read.
	for seq := uint64(1); seq < head.Checkpoint; seq++ {
		if err := strg.Delete(ctx, entryKey(seq)); err != nil {
			t.Fatal(err)
		}
	}
	b := startServer(t, strg, cfg)
	if p := b.AccessLog().Problem(); p != nil {
		t.Errorf("Problem = %+v", p)
	}
	for i, token := range tokens {
		if _, err := b.Keys().Verify(ctx, token); err != nil {
			t.Errorf("key %d: %v", i, err)
		}
	}
}

// TestAccessLogCheckpointsWaitForConfirmation: while entries a fallback
// key signed await confirmation, realm writes no periodic checkpoint,
// which would adopt them unseen.
func TestAccessLogCheckpointsWaitForConfirmation(t *testing.T) {
	defer func(n uint64) { checkpointEvery = n }(checkpointEvery)
	checkpointEvery = 3
	ctx := context.Background()
	oldSecret, newSecret := authtest.NewSecret(t), authtest.NewSecret(t)
	strg := newStorage(t)
	startServer(t, strg, secrets(t, oldSecret))
	b := startServer(t, strg, secrets(t, newSecret, oldSecret))
	create := func(n int) {
		for i := range n {
			if _, _, err := b.Keys().Create(ctx, NewKeyRequest{Name: "k" + strconv.Itoa(i), Access: AccessRead}, "admin@example.com"); err != nil {
				t.Fatal(err)
			}
		}
	}
	create(5)
	if got := kinds(logOf(t, b)); slices.Contains(got, "checkpoint:periodic") {
		t.Errorf("entries = %v, want no periodic checkpoint before confirmation", got)
	}
	if _, err := b.AccessLog().Confirm(ctx, "admin@example.com"); err != nil {
		t.Fatal(err)
	}
	create(3)
	if got := kinds(logOf(t, b)); !slices.Contains(got, "checkpoint:periodic") {
		t.Errorf("entries = %v, want a periodic checkpoint after confirmation", got)
	}
}

// TestAccessLogCurrentProblem checks that CurrentProblem reads the log
// again once this server's view is a few seconds old, and not before.
func TestAccessLogCurrentProblem(t *testing.T) {
	strg := newStorage(t)
	a := startServer(t, strg, Config{})
	l := a.AccessLog()
	ctx := context.Background()

	writeEntry(t, strg, Entry{Seq: 2, Time: time.Now().UTC(), Actor: "attacker", Kind: EntryKeyCreated, Key: &planted}, "")
	if p := l.CurrentProblem(ctx); p != nil {
		t.Errorf("CurrentProblem on a view just read = %+v, want it not read again", p)
	}

	age(l, keyRefreshInterval)
	if p := l.CurrentProblem(ctx); p == nil || p.Reason != problemSignature || p.Seq != 2 {
		t.Errorf("CurrentProblem on an aged view = %+v, want the unsigned entry 2", p)
	}

	// a read that fails is not tried again at once
	failing := &failingGets{Storage: strg}
	l.strg = failing
	age(l, keyRefreshInterval)
	l.CurrentProblem(ctx)
	l.CurrentProblem(ctx)
	if n := failing.gets.Load(); n != 1 {
		t.Errorf("CurrentProblem read a failing log %d times, want once", n)
	}
	l.strg = strg
}

// age makes l's view as old as d, as if this server read the log that long
// ago.
func age(l *AccessLog, d time.Duration) {
	aged := *l.view.Load()
	aged.loadedAt = time.Now().Add(-d)
	l.view.Store(&aged)
}

// failingGets is storage whose reads fail, counting them.
type failingGets struct {
	storage.Storage
	gets atomic.Int64
}

func (f *failingGets) Get(context.Context, string) (*storage.StorageEntry, error) {
	f.gets.Add(1)
	return nil, errors.New("storage is down")
}

// TestAccessLogWaitersShareAFailedRead: a request that began before a read
// of the log failed is told of that failure, rather than each request that
// waited for the read reading the failing storage again in turn. One that
// began after it reads again.
func TestAccessLogWaitersShareAFailedRead(t *testing.T) {
	ctx := context.Background()
	strg := newStorage(t)
	l := startServer(t, strg, Config{}).AccessLog()
	failing := &failingGets{Storage: strg}
	l.strg = failing
	age(l, time.Hour)

	if _, err := l.refreshIfOlder(ctx, keyRefreshInterval, true); err == nil {
		t.Fatal("read a failing log without an error")
	}
	failedAt := l.failed.Load().at
	tests := []struct {
		name  string
		asked time.Time
		reads int64
	}{
		{"a request that began before the read failed", failedAt.Add(-time.Nanosecond), 1},
		{"a request that began as it failed", failedAt, 2},
	}
	for _, tt := range tests {
		if _, err := l.refreshAsked(ctx, tt.asked, keyRefreshInterval, true); err == nil {
			t.Errorf("%s read a failing log without an error", tt.name)
		}
		if n := failing.gets.Load(); n != tt.reads {
			t.Errorf("%s: %d reads of the failing log, want %d", tt.name, n, tt.reads)
		}
	}
}

// refusesDoneContexts is storage that refuses a read whose context is done,
// as a backend that reads over a network does.
type refusesDoneContexts struct{ storage.Storage }

func (s refusesDoneContexts) Get(ctx context.Context, key string) (*storage.StorageEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.Storage.Get(ctx, key)
}

// TestAccessLogReadOutlivesItsRequest: the read of the log that one request
// starts serves every request, so it does not fail because that request's
// client hung up. Otherwise anyone could keep signed-in users from their
// stored grants, with an API key no server knows on requests they abandon.
func TestAccessLogReadOutlivesItsRequest(t *testing.T) {
	ctx := context.Background()
	strg := newStorage(t)
	a := startServer(t, strg, Config{})
	if _, err := a.Grants().Add(ctx, editorOf()("dev@other.io"), grantAdmin); err != nil {
		t.Fatal(err)
	}
	l := a.AccessLog()
	l.strg = refusesDoneContexts{strg}
	age(l, time.Minute)

	hungUp, cancel := context.WithCancel(ctx)
	cancel()
	unknown := KeyPrefix + strings.Repeat("a", 16) + "_" + strings.Repeat("b", 64)
	if _, err := a.Keys().Verify(hungUp, unknown); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("Verify of an unknown key, for a client that hung up = %v, want ErrInvalidKey", err)
	}
	if n := len(l.storedGrants(ctx, false)); n != 1 {
		t.Errorf("stored grants that count for the next request = %d, want 1", n)
	}
}

// TestAccessLogGivesUpWaiting checks that a request waiting for another's
// read or write of the log ends when its context does, which is no failure
// to read the log.
func TestAccessLogGivesUpWaiting(t *testing.T) {
	a := startServer(t, newStorage(t), Config{})
	l := a.AccessLog()
	age(l, time.Minute)
	if err := l.lock(context.Background()); err != nil {
		t.Fatal(err)
	}
	for name, request := range map[string]func(context.Context) error{
		"creating a key": func(ctx context.Context) error {
			_, _, err := a.Keys().Create(ctx, NewKeyRequest{Name: "k", Access: AccessRead}, "admin@example.com")
			return err
		},
		"listing the keys": func(ctx context.Context) error {
			_, err := a.Keys().List(ctx)
			return err
		},
		"an unknown key": func(ctx context.Context) error {
			_, err := a.Keys().Verify(ctx, plantedToken)
			return err
		},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		if err := request(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s while the log is in use = %v, want context.DeadlineExceeded", name, err)
		}
		cancel()
	}
	if f := l.failed.Load(); f != nil {
		t.Errorf("recorded a failed read of the log: %v", f.err)
	}
	l.mu.Release(1)
	if _, err := a.Keys().List(context.Background()); err != nil {
		t.Errorf("listing the keys afterwards = %v", err)
	}
}

// panicsOnEntries is storage that panics when an entry of the access log is
// read, and not when its head is.
type panicsOnEntries struct{ storage.Storage }

func (s panicsOnEntries) Get(ctx context.Context, key string) (*storage.StorageEntry, error) {
	if key != accessKey {
		panic("boom")
	}
	return s.Storage.Get(ctx, key)
}

// TestAccessLogPageRaisesAReadsPanic checks that a panic in a read of a page's
// entries, which run in goroutines of their own, reaches the caller, which can
// recover it, and does not end the process.
func TestAccessLogPageRaisesAReadsPanic(t *testing.T) {
	strg := newStorage(t)
	a := startServer(t, strg, Config{})
	if _, err := a.Grants().Add(t.Context(), editorOf()("dev@other.io"), grantAdmin); err != nil {
		t.Fatal(err)
	}
	l := a.AccessLog()
	l.strg = panicsOnEntries{strg}
	defer func() {
		if got := fmt.Sprint(recover()); !strings.Contains(got, "boom") || !strings.Contains(got, "panicsOnEntries") {
			t.Errorf("recovered %q, want the read's panic and where it was", got)
		}
	}()
	_, err := l.Entries(t.Context(), 0, 0)
	t.Errorf("Entries = %v, want the read's panic", err)
}
