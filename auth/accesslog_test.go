package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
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

// noEntrysHash is a hash no entry has.
var noEntrysHash = hashBody([]byte("no entry of the log"))

// plant stores the unsigned entry of planted at seq, as the log's newest.
func plant(t *testing.T, strg storage.Storage, seq uint64) {
	t.Helper()
	writeEntry(t, strg, Entry{Seq: seq, Time: time.Now(), Actor: "attacker", Kind: EntryKeyCreated, Key: &planted}, "")
}

// headOf returns the log's head, as a server of it reads it.
func headOf(t *testing.T, a *Authenticator) logHead {
	t.Helper()
	head, err := a.AccessLog().readHead(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return *head
}

func headJSON(t *testing.T, head logHead) []byte {
	t.Helper()
	b, err := json.Marshal(head)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// putHead stores value where the log's head is, or deletes the head when value
// is nil.
func putHead(t *testing.T, strg storage.Storage, value []byte) {
	t.Helper()
	var err error
	if value == nil {
		err = strg.Delete(context.Background(), accessKey)
	} else {
		err = strg.Put(context.Background(), storage.StorageEntry{Key: accessKey, Value: value})
	}
	if err != nil {
		t.Fatal(err)
	}
}

// checkKeys checks that a, called name, accepts the key good and refuses the
// key revoked.
func checkKeys(t *testing.T, name string, a *Authenticator, good, revoked string) {
	t.Helper()
	if _, err := a.Keys().Verify(context.Background(), good); err != nil {
		t.Errorf("%s: the good key: %v", name, err)
	}
	if _, err := a.Keys().Verify(context.Background(), revoked); err == nil {
		t.Errorf("%s accepts the revoked key", name)
	}
}

// writeHead stores head as the log's head.
func writeHead(t *testing.T, strg storage.Storage, head logHead) {
	t.Helper()
	putHead(t, strg, headJSON(t, head))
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
	checkRollback(t, a, token)

	// A server started after cannot tell: phase 2 of the design catches it.
	b := startServer(t, strg, cfg)
	if p := b.AccessLog().Problem(); p != nil {
		t.Errorf("a server started after: Problem = %+v", p)
	}
	if _, err := b.Keys().Verify(ctx, token); err != nil {
		t.Errorf("a server started after the rollback refuses the restored key: %v", err)
	}
}

// checkRollback checks that the running server a reports a rollback from entry
// 3, and still refuses access changes, and token, whose key that entry revoked.
func checkRollback(t *testing.T, a *Authenticator, token string) {
	t.Helper()
	ctx := context.Background()
	if p := refreshed(t, a).Problem(); p == nil || p.Reason != "rollback" || p.Seq != 3 {
		t.Errorf("Problem = %+v, want a rollback from entry 3", p)
	}
	if _, err := a.Keys().Verify(ctx, token); err == nil {
		t.Error("a running server accepts the revoked key again")
	}
	if _, _, err := a.Keys().Create(ctx, NewKeyRequest{Name: "x", Access: AccessRead}, "admin@example.com"); !errors.Is(err, ErrAccessChangesRefused) {
		t.Errorf("Create after a rollback = %v, want ErrAccessChangesRefused", err)
	}
}

// TestAccessLogRollbackWrittenOver restores an older copy of the log, and lets
// another server write past the newest entry a running one had read before that
// one reads the log again: the head is then no older than what it had read.
func TestAccessLogRollbackWrittenOver(t *testing.T) {
	ctx := context.Background()
	defer func(n uint64) { checkpointEvery = n }(checkpointEvery)
	checkpointEvery = 5
	for _, tt := range []struct {
		name       string
		writes     int
		checkpoint uint64 // the newest, once they are written
	}{
		{name: "before a checkpoint", writes: 2},
		{name: "past a checkpoint", writes: 4, checkpoint: 6},
	} {
		t.Run(tt.name, func(t *testing.T) {
			strg := newStorage(t)
			a := startServer(t, strg, Config{})
			key, token, err := a.Keys().Create(ctx, NewKeyRequest{Name: "leaked", Access: AccessWrite}, "admin@example.com")
			if err != nil {
				t.Fatal(err)
			}
			older := headOf(t, a)
			if err := a.Keys().Revoke(ctx, key.ID, "admin@example.com"); err != nil {
				t.Fatal(err)
			}
			writeHead(t, strg, older)
			b := startServer(t, strg, Config{})
			for range tt.writes {
				if _, _, err := b.Keys().Create(ctx, NewKeyRequest{Name: "new", Access: AccessRead}, "admin@example.com"); err != nil {
					t.Fatal(err)
				}
			}
			if head := headOf(t, b); head.Seq <= 3 || head.Checkpoint != tt.checkpoint {
				t.Fatalf("head = %+v, want one past entry 3, whose checkpoint is %d", head, tt.checkpoint)
			}

			checkRollback(t, a, token)
			if _, err := a.AccessLog().Repair(ctx, "admin@example.com"); !errors.Is(err, ErrAccessChangesRefused) {
				t.Errorf("Repair of a rollback = %v, want ErrAccessChangesRefused", err)
			}
			for _, e := range logOf(t, a).Entries {
				if want := e.Seq > 3; e.Ignored != want {
					t.Errorf("entry %d: Ignored = %v, want %v", e.Seq, e.Ignored, want)
				}
			}
		})
	}
}

// TestAccessLogRepairPastAppliedEntry damages the newest entry a running server
// had read, and repairs the log on another: that is no rollback, and the running
// server follows the repair.
func TestAccessLogRepairPastAppliedEntry(t *testing.T) {
	ctx := context.Background()
	unreadable := func(t *testing.T, strg storage.Storage) {
		if err := strg.Put(ctx, storage.StorageEntry{Key: entryKey(3), Value: []byte("{")}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		name   string
		damage func(t *testing.T, strg storage.Storage)
	}{
		{"unreadable", unreadable},
		{"unreadable, and the head gone", func(t *testing.T, strg storage.Storage) {
			unreadable(t, strg)
			putHead(t, strg, nil)
		}},
		{"replaced by an unsigned one", func(t *testing.T, strg storage.Storage) { plant(t, strg, 3) }},
		{"missing", func(t *testing.T, strg storage.Storage) {
			if err := strg.Delete(ctx, entryKey(3)); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			strg := newStorage(t)
			a := startServer(t, strg, Config{})
			for _, name := range []string{"one", "two"} {
				if _, _, err := a.Keys().Create(ctx, NewKeyRequest{Name: name, Access: AccessRead}, "admin@example.com"); err != nil {
					t.Fatal(err)
				}
			}
			tt.damage(t, strg)
			b := startServer(t, strg, Config{})
			if _, err := b.AccessLog().Repair(ctx, "admin@example.com"); err != nil {
				t.Fatal(err)
			}
			if _, _, err := b.Keys().Create(ctx, NewKeyRequest{Name: "after", Access: AccessRead}, "admin@example.com"); err != nil {
				t.Fatal(err)
			}
			if p := refreshed(t, a).Problem(); p != nil {
				t.Errorf("Problem = %+v after the repair", p)
			}
			if got, want := logOf(t, a).Newest, logOf(t, b).Newest; got != want {
				t.Errorf("the running server is at %+v, want %+v", got, want)
			}
		})
	}
}

// TestAccessLogDamagedHead changes the log's head, which is not signed, and
// none of its entries: no entry may stop counting, the revocation the log
// ends with least of all, and a repair clears it.
func TestAccessLogDamagedHead(t *testing.T) {
	ctx := context.Background()
	cfg := Config{}
	create := NewKeyRequest{Name: "x", Access: AccessRead}

	// Each case starts from a log of a config loaded (1), two keys created
	// (2, 3), and the first of them revoked (4).
	tests := []struct {
		name   string
		damage func(head logHead) []byte
	}{
		{"another hash", func(head logHead) []byte { head.Hash = noEntrysHash; return headJSON(t, head) }},
		{"an earlier entry's number", func(head logHead) []byte { head.Seq = 3; return headJSON(t, head) }},
		{"no entry's number", func(head logHead) []byte { head.Seq = 0; return headJSON(t, head) }},
		{"not JSON", func(head logHead) []byte { return headJSON(t, head)[1:] }},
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

			putHead(t, strg, tt.damage(headOf(t, running)))

			checkDamaged := func(name string, a *Authenticator) {
				t.Helper()
				// the same on every read, not only the first
				for range 2 {
					if p := refreshed(t, a).Problem(); p == nil || p.Reason != "chain" || p.Seq != 5 || p.Message == "" {
						t.Errorf("%s: Problem = %+v, want chain at entry 5, after the newest", name, p)
					}
				}
				checkKeys(t, name, a, goodToken, revokedToken)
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
			checkKeys(t, "a running server", running, goodToken, revokedToken)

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
				checkKeys(t, name, a, goodToken, revokedToken)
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
		writeHead(t, strg, logHead{Seq: 3, Hash: noEntrysHash, Checkpoint: 3})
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

// TestAccessLogDamagedHeadPastFailures checks that a damaged head brings back
// no revoked key when the log holds entries that fail their checks, which a
// server passes by only from a checkpoint after them: the head names the
// newest, and is not signed.
func TestAccessLogDamagedHeadPastFailures(t *testing.T) {
	ctx := context.Background()
	admin := "admin@example.com"
	// createKeys creates two keys, and returns the second's token, then the
	// first's with its ID: the key to revoke.
	createKeys := func(t *testing.T, a *Authenticator) (good, revoked, id string) {
		t.Helper()
		create := NewKeyRequest{Name: "x", Access: AccessRead}
		k, revoked, err := a.Keys().Create(ctx, create, admin)
		if err != nil {
			t.Fatal(err)
		}
		if _, good, err = a.Keys().Create(ctx, create, admin); err != nil {
			t.Fatal(err)
		}
		return good, revoked, k.ID
	}
	revoke := func(t *testing.T, a *Authenticator, id string) {
		t.Helper()
		if err := a.Keys().Revoke(ctx, id, admin); err != nil {
			t.Fatal(err)
		}
	}
	repair := func(t *testing.T, a *Authenticator) LoggedEntry {
		t.Helper()
		e, err := a.AccessLog().Repair(ctx, admin)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	failAndRepair := func(t *testing.T, strg storage.Storage, a *Authenticator) {
		t.Helper()
		plant(t, strg, headOf(t, a).Seq+1)
		repair(t, a)
	}
	// rotate starts a log with one secret and confirms its entries with
	// another, and returns the config of a server that holds only that one.
	rotate := func(t *testing.T, strg storage.Storage, start func(a *Authenticator)) Config {
		t.Helper()
		oldSecret, newSecret := authtest.NewSecret(t), authtest.NewSecret(t)
		start(startServer(t, strg, secrets(t, oldSecret)))
		if _, err := startServer(t, strg, secrets(t, newSecret, oldSecret)).AccessLog().Confirm(ctx, admin); err != nil {
			t.Fatal(err)
		}
		return secrets(t, newSecret)
	}

	// Each history creates two keys, writes a checkpoint at entry 5 and
	// another after it, and then revokes the first key. It returns the config
	// to start servers with.
	histories := []struct {
		name string
		run  func(t *testing.T, strg storage.Storage) (cfg Config, good, revoked string)
	}{
		{"two repairs", func(t *testing.T, strg storage.Storage) (cfg Config, good, revoked string) {
			a := startServer(t, strg, cfg)
			good, revoked, id := createKeys(t, a)
			failAndRepair(t, strg, a)
			failAndRepair(t, strg, a)
			revoke(t, a, id)
			return cfg, good, revoked
		}},
		{"a rotation and a repair", func(t *testing.T, strg storage.Storage) (cfg Config, good, revoked string) {
			var id string
			cfg = rotate(t, strg, func(a *Authenticator) { good, revoked, id = createKeys(t, a) })
			a := startServer(t, strg, cfg)
			failAndRepair(t, strg, a)
			revoke(t, a, id)
			return cfg, good, revoked
		}},
	}
	damages := []struct {
		name string
		// damage returns what to store as the head, or nil to delete it
		damage func(head logHead) []byte
		// sound reports that the head still names the newest entry, so that
		// nothing is wrong once a server finds the checkpoint itself
		sound bool
	}{
		{"not JSON", func(logHead) []byte { return []byte("{") }, false},
		{"an empty object", func(logHead) []byte { return []byte("{}") }, false},
		{"deleted", func(logHead) []byte { return nil }, false},
		{"another hash, and no checkpoint", func(h logHead) []byte {
			return headJSON(t, logHead{Seq: h.Seq, Hash: noEntrysHash})
		}, false},
		{"no checkpoint", func(h logHead) []byte { return headJSON(t, logHead{Seq: h.Seq, Hash: h.Hash}) }, true},
		{"an entry that is no checkpoint", func(h logHead) []byte { h.Checkpoint = 2; return headJSON(t, h) }, true},
		{"an older checkpoint", func(h logHead) []byte { h.Checkpoint = 5; return headJSON(t, h) }, true},
	}
	for _, hist := range histories {
		for _, tt := range damages {
			t.Run(hist.name+", "+tt.name, func(t *testing.T) {
				strg := newStorage(t)
				cfg, good, revoked := hist.run(t, strg)
				before := startServer(t, strg, cfg)
				if p := before.AccessLog().Problem(); p != nil {
					t.Fatalf("Problem before the damage = %+v", p)
				}
				head := headOf(t, before)
				putHead(t, strg, tt.damage(head))

				a := startServer(t, strg, cfg)
				checkKeys(t, "a server started after", a, good, revoked)
				if tt.sound {
					if p := refreshed(t, a).Problem(); p != nil {
						t.Errorf("Problem = %+v, want none: the head names the newest entry", p)
					}
					return
				}
				// the same on every read, not only the first
				for range 2 {
					if p := refreshed(t, a).Problem(); p == nil || p.Reason != "chain" || p.Seq != head.Seq+1 {
						t.Errorf("Problem = %+v, want chain at entry %d, after the newest", p, head.Seq+1)
					}
				}
				if e := repair(t, a); e.Seq != head.Seq+1 || e.Prev != head.Hash || len(e.Discarded) != 0 {
					t.Errorf("repair = %+v, want a checkpoint at entry %d, following the newest and discarding none", e, head.Seq+1)
				}
				repaired := startServer(t, strg, cfg)
				if p := repaired.AccessLog().Problem(); p != nil {
					t.Errorf("Problem = %+v after the repair", p)
				}
				checkKeys(t, "a server started after the repair", repaired, good, revoked)
			})
		}
	}

	t.Run("a server that saw the failure", func(t *testing.T) {
		strg := newStorage(t)
		a := startServer(t, strg, Config{})
		good, revoked, id := createKeys(t, a)
		plant(t, strg, 4)
		saw := startServer(t, strg, Config{})
		if p := saw.AccessLog().Problem(); p == nil || p.Seq != 4 {
			t.Fatalf("Problem = %+v, want entry 4 to fail", p)
		}
		repair(t, a)
		revoke(t, a, id)
		putHead(t, strg, []byte("{"))
		if p := refreshed(t, saw).Problem(); p == nil || p.Seq != 7 {
			t.Errorf("Problem = %+v, want chain at entry 7, after the newest", p)
		}
		checkKeys(t, "the server", saw, good, revoked)
	})

	// Each puts right what failed, with no repair.
	t.Run("the head put back", func(t *testing.T) {
		strg := newStorage(t)
		a := startServer(t, strg, Config{})
		good, revoked, id := createKeys(t, a)
		failAndRepair(t, strg, a)
		head := headOf(t, a)
		putHead(t, strg, []byte("{"))
		started := startServer(t, strg, Config{})
		if started.AccessLog().Problem() == nil {
			t.Fatal("no Problem with a damaged head")
		}
		writeHead(t, strg, head)
		revoke(t, a, id)
		if p := refreshed(t, started).Problem(); p != nil {
			t.Errorf("Problem = %+v, want none", p)
		}
		checkKeys(t, "the server", started, good, revoked)
	})
	for name, seq := range map[string]uint64{"an entry put back": 7, "a checkpoint put back": 5} {
		t.Run(name, func(t *testing.T) {
			strg := newStorage(t)
			a := startServer(t, strg, Config{})
			good, revoked, id := createKeys(t, a)
			failAndRepair(t, strg, a)
			revoke(t, a, id)
			createKeys(t, a)
			stored, err := strg.Get(ctx, entryKey(seq))
			if err != nil {
				t.Fatal(err)
			}
			if err := strg.Put(ctx, storage.StorageEntry{Key: entryKey(seq), Value: []byte("{")}); err != nil {
				t.Fatal(err)
			}
			started := startServer(t, strg, Config{})
			if refreshed(t, started).Problem() == nil {
				t.Fatal("no Problem with a damaged entry")
			}
			if err := strg.Put(ctx, *stored); err != nil {
				t.Fatal(err)
			}
			if p := refreshed(t, started).Problem(); p != nil {
				t.Errorf("Problem = %+v, want none", p)
			}
			checkKeys(t, "the server", started, good, revoked)
		})
	}

	// A backup restored without deleting what was written since leaves signed
	// entries past the newest, which are no part of the log.
	for _, rotated := range []bool{false, true} {
		t.Run(fmt.Sprintf("entries a restore abandoned, rotated=%v", rotated), func(t *testing.T) {
			strg := newStorage(t)
			cfg := Config{}
			if rotated {
				cfg = rotate(t, strg, func(*Authenticator) {})
			}
			a := startServer(t, strg, cfg)
			good, revoked, id := createKeys(t, a)
			backup := headOf(t, a)
			createKeys(t, a)
			failAndRepair(t, strg, a)
			newest := headOf(t, a).Seq

			writeHead(t, strg, backup)
			revoke(t, startServer(t, strg, cfg), id)
			putHead(t, strg, []byte("{"))
			started := startServer(t, strg, cfg)
			if p := started.AccessLog().Problem(); p == nil || p.Seq != backup.Seq+2 {
				t.Errorf("Problem = %+v, want one at entry %d, after the revocation", p, backup.Seq+2)
			}
			checkKeys(t, "the server", started, good, revoked)
			if e := repair(t, started); e.Seq != newest+1 {
				t.Errorf("repair at entry %d, want %d, after every entry stored", e.Seq, newest+1)
			}
			checkKeys(t, "a server started after the repair", startServer(t, strg, cfg), good, revoked)
		})
	}

	// A repair must not overwrite an entry that the head leaves out.
	t.Run("the newest entry and the head damaged", func(t *testing.T) {
		strg := newStorage(t)
		createKeys(t, startServer(t, strg, Config{}))
		plant(t, strg, 4)
		putHead(t, strg, []byte("{"))
		a := startServer(t, strg, Config{})
		page := logOf(t, a)
		if p := page.Problem; p == nil || p.Reason != "signature" || p.Seq != 4 {
			t.Errorf("Problem = %+v, want a signature failure at entry 4", p)
		}
		if len(page.Entries) != 4 || !page.Entries[0].Ignored || page.Entries[1].Ignored {
			t.Errorf("entries = %+v, want all 4, only entry 4 ignored", page.Entries)
		}
		if e := repair(t, a); e.Seq != 5 || !slices.Equal(e.Discarded, []uint64{4}) {
			t.Errorf("repair = %+v, want a checkpoint at entry 5, discarding entry 4", e)
		}
	})

	// Entries are numbered one by one, so no damage makes a repair list, or go
	// on from, a number far past them.
	for name, damage := range map[string]func(t *testing.T, strg storage.Storage){
		"a stray number": func(t *testing.T, strg storage.Storage) {
			if err := strg.Put(ctx, storage.StorageEntry{Key: entryKey(math.MaxUint64), Value: []byte("{}")}); err != nil {
				t.Fatal(err)
			}
			putHead(t, strg, nil)
		},
		"a head far past the entries": func(t *testing.T, strg storage.Storage) {
			writeHead(t, strg, logHead{Seq: math.MaxUint64, Hash: noEntrysHash})
		},
	} {
		t.Run(name, func(t *testing.T) {
			strg := newStorage(t)
			createKeys(t, startServer(t, strg, Config{}))
			damage(t, strg)
			a := startServer(t, strg, Config{})
			if page := logOf(t, a); page.Problem == nil || len(page.Entries) != 3 {
				t.Fatalf("Problem = %+v with entries %v, want one, with all 3", page.Problem, kinds(page))
			}
			if e := repair(t, a); e.Seq != 4 || len(e.Discarded) != 0 {
				t.Errorf("repair = %+v, want a checkpoint at entry 4, discarding none", e)
			}
		})
	}

	// What a repair discards is judged on what is stored when it is made.
	t.Run("a repair once the checkpoint is put back", func(t *testing.T) {
		strg := newStorage(t)
		a := startServer(t, strg, Config{})
		good, revoked, id := createKeys(t, a)
		failAndRepair(t, strg, a)
		revoke(t, a, id)
		cp, err := strg.Get(ctx, entryKey(5))
		if err != nil {
			t.Fatal(err)
		}
		if err := strg.Put(ctx, storage.StorageEntry{Key: entryKey(5), Value: []byte("{")}); err != nil {
			t.Fatal(err)
		}
		putHead(t, strg, []byte("{"))
		started := startServer(t, strg, Config{})
		if err := strg.Put(ctx, *cp); err != nil {
			t.Fatal(err)
		}
		if e := repair(t, started); e.Seq != 7 || len(e.Discarded) != 0 {
			t.Errorf("repair = %+v, want a checkpoint at entry 7, discarding none", e)
		}
		checkKeys(t, "a server started after the repair", startServer(t, strg, Config{}), good, revoked)
	})

	t.Run("a rollback to the last good entry", func(t *testing.T) {
		strg := newStorage(t)
		oldSecret, newSecret := authtest.NewSecret(t), authtest.NewSecret(t)
		_, _, id := createKeys(t, startServer(t, strg, secrets(t, oldSecret)))
		behind := startServer(t, strg, secrets(t, oldSecret))
		backup := headOf(t, behind)
		// what the new secret's key signs, a server without it cannot check
		revoke(t, startServer(t, strg, secrets(t, newSecret, oldSecret)), id)
		if p := refreshed(t, behind).Problem(); p == nil || p.Reason != "signature" {
			t.Fatalf("Problem = %+v, want a signature failure", p)
		}
		writeHead(t, strg, backup)
		if p := refreshed(t, behind).Problem(); p == nil || p.Reason != "rollback" {
			t.Errorf("Problem = %+v, want a rollback", p)
		}
	})

	t.Run("a head that names an abandoned checkpoint", func(t *testing.T) {
		strg := newStorage(t)
		a := startServer(t, strg, Config{})
		good, revoked, id := createKeys(t, a)
		backup := headOf(t, a)
		createKeys(t, a)
		failAndRepair(t, strg, a)
		abandoned := headOf(t, a)
		writeHead(t, strg, backup)
		running := startServer(t, strg, Config{})
		revoke(t, running, id)
		writeHead(t, strg, abandoned)
		for range 2 {
			if p := refreshed(t, running).Problem(); p == nil || p.Reason != "chain" {
				t.Errorf("Problem = %+v, want a chain failure", p)
			}
		}
		checkKeys(t, "a running server", running, good, revoked)
	})

	t.Run("a log begun as the server reads it", func(t *testing.T) {
		strg := newStorage(t)
		createKeys(t, startServer(t, strg, Config{}))
		if p := startServer(t, &missesHeadOnce{Storage: strg}, Config{}).AccessLog().Problem(); p != nil {
			t.Errorf("Problem = %+v, want none", p)
		}
	})

	// The head is stored last, so what follows the entry a sound one names is
	// of a write that never finished.
	t.Run("a repair cut short", func(t *testing.T) {
		strg := newStorage(t)
		a := startServer(t, strg, Config{})
		createKeys(t, a)
		plant(t, strg, 4)
		unfinished := headOf(t, a)
		repair(t, a)
		writeHead(t, strg, unfinished)
		if p := startServer(t, strg, Config{}).AccessLog().Problem(); p == nil || p.Reason != "signature" || p.Seq != 4 {
			t.Errorf("Problem = %+v, want a signature failure at entry 4, still to repair", p)
		}
	})
	t.Run("a first write cut short", func(t *testing.T) {
		strg := newStorage(t)
		startServer(t, strg, Config{})
		putHead(t, strg, nil)
		a := startServer(t, strg, Config{})
		if page := logOf(t, a); page.Problem != nil || len(page.Entries) != 1 {
			t.Errorf("Problem = %+v with entries %v, want none, and entry 1 written again", page.Problem, kinds(page))
		}
	})

	t.Run("reads a bounded number of entries, once", func(t *testing.T) {
		defer func(n uint64) { checkpointEvery = n }(checkpointEvery)
		checkpointEvery = 2
		strg := newStorage(t)
		a := startServer(t, strg, secrets(t, authtest.NewSecret(t)))
		for range 20 {
			createKeys(t, a)
		}
		// no entry passes its checks with another secret
		counted := &countsGets{Storage: strg}
		started := startServer(t, counted, secrets(t, authtest.NewSecret(t)))
		if p := started.AccessLog().Problem(); p == nil || p.Reason != "signature" || p.Seq != 1 {
			t.Fatalf("Problem = %+v, want a signature failure at entry 1", p)
		}
		if n, stored := counted.n.Swap(0), headOf(t, a).Seq; n > 30 || stored < 40 {
			t.Errorf("starting read %d of %d entries, want at most 30", n, stored)
		}
		refreshed(t, started)
		if n := counted.n.Load(); n > 5 {
			t.Errorf("the next read of the log read %d entries, want at most 5", n)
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

// missesHeadOnce has no head of the access log the first time it is read, as
// before another server writes the log's first entries.
type missesHeadOnce struct {
	storage.Storage
	read atomic.Bool
}

func (s *missesHeadOnce) Get(ctx context.Context, key string) (*storage.StorageEntry, error) {
	if key == accessKey && !s.read.Swap(true) {
		return nil, &storage.NotFoundError{Key: key}
	}
	return s.Storage.Get(ctx, key)
}

// countsGets counts the entries read from it.
type countsGets struct {
	storage.Storage
	n atomic.Int64
}

func (s *countsGets) Get(ctx context.Context, key string) (*storage.StorageEntry, error) {
	s.n.Add(1)
	return s.Storage.Get(ctx, key)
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
