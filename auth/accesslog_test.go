package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/steviebps/realm/pkg/storage"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// testAdminKey is the admin key of the servers these tests start: auth
// needs a provider or an admin key.
const testAdminKey = testSecret + "-admin"

// testSigningKey returns a new P-256 signing key as PKCS#8 PEM, and its
// public key as PEM.
func testSigningKey(t *testing.T) (private, public string) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pemOf(t, k), publicPEM(t, &k.PublicKey)
}

func pemOf(t *testing.T, k any) string {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

func publicPEM(t *testing.T, k any) string {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

// startServer starts an Authenticator over strg as a server starts one:
// another replica, or the same one restarted.
func startServer(t *testing.T, strg storage.Storage, cfg Config) *Authenticator {
	t.Helper()
	if cfg.AdminKey == "" {
		cfg.AdminKey = testAdminKey
	}
	a, err := New(context.Background(), cfg, strg)
	if err != nil {
		t.Fatal(err)
	}
	return a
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

// refreshed reads what changed in storage since a last looked, as a
// server does when it reloads its keys.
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

// writeEntry stores e at e.Seq, signed with signer (unsigned when it is
// empty), and points the log's head at it: what someone who can write the
// storage, but holds no signing key, can do.
func writeEntry(t *testing.T, strg storage.Storage, e Entry, signer string) {
	t.Helper()
	ctx := context.Background()
	if e.Seq > 1 && e.Prev == "" {
		e.Prev = hashBody(storedBody(t, strg, e.Seq-1))
	}
	var s *logSigner
	if signer != "" {
		var err error
		if s, err = parseSigningKey(signer); err != nil {
			t.Fatal(err)
		}
		e.SignedBy = s.id
	}
	body, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := s.record(body)
	if err != nil {
		t.Fatal(err)
	}
	if err := strg.Put(ctx, storage.StorageEntry{Key: entryKey(e.Seq), Value: rec}); err != nil {
		t.Fatal(err)
	}
	head, _ := json.Marshal(logHead{Seq: e.Seq, Hash: hashBody(body)})
	if err := strg.Put(ctx, storage.StorageEntry{Key: accessKey, Value: head}); err != nil {
		t.Fatal(err)
	}
}

// plantedToken belongs to planted, a key someone wrote into storage.
const plantedToken = TokenPrefix + "feedfacefeedface_s"

var planted = Key{ID: "feedfacefeedface", Name: "planted", Access: AccessWrite, Path: "/", CreatedBy: "attacker", Hash: hashSecret("s")}

func TestAccessLogRecordsChanges(t *testing.T) {
	ctx := context.Background()
	strg := newStorage(t)
	signing, _ := testSigningKey(t)
	cfg := Config{SigningKey: signing}
	a := startServer(t, strg, cfg)

	k1, token1, err := a.Keys().Create(ctx, NewKeyRequest{Name: "sdk", Access: AccessRead, Path: "/prod/"}, "admin@example.com")
	if err != nil {
		t.Fatal(err)
	}
	_, token2, err := a.Keys().Create(ctx, NewKeyRequest{Name: "ci", Access: AccessWrite}, "key:admin")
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
	if want := []string{"admin@example.com", "key:admin", "admin@example.com", "config"}; !slices.Equal(actors, want) {
		t.Errorf("actors = %v, want %v", actors, want)
	}
	if e := page.Entries[0]; e.Key == nil || e.Key.ID != k1.ID || e.Key.Name != "sdk" {
		t.Errorf("revocation = %+v, want it to name the key revoked", e.Key)
	}
	if !page.Signed || page.Problem != nil || page.Newest.Seq != 4 || page.Newest.Hash == "" {
		t.Errorf("page = signed %v, problem %v, newest %+v", page.Signed, page.Problem, page.Newest)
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
		if body := string(storedBody(t, strg, seq)); strings.Contains(body, testAdminKey) || strings.Contains(body, "PRIVATE KEY") {
			t.Errorf("entry %d holds a secret: %s", seq, body)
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
		e.Config.AdminKey == "" || e.Config.SigningKey == "" || e.Config.SigningKey != e.SignedBy {
		t.Errorf("newest entry = %+v (config %+v), want the changed config, with its keys' fingerprints", e, e.Config)
	}
}

func TestAccessLogTampering(t *testing.T) {
	ctx := context.Background()
	signing, _ := testSigningKey(t)
	other, _ := testSigningKey(t)
	cfg := Config{SigningKey: signing}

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
			head, _ := json.Marshal(logHead{Seq: 4, Hash: hashBody(storedBody(t, strg, 3))})
			if err := strg.Put(ctx, storage.StorageEntry{Key: accessKey, Value: head}); err != nil {
				t.Fatal(err)
			}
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

// recordSig returns the signature stored with the entry at seq.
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

	signing, _ := testSigningKey(t)
	strg := newStorage(t)
	startServer(t, strg, Config{SigningKey: signing})
	writeEntry(t, strg, Entry{Seq: 2, Time: time.Now(), Actor: "attacker", Kind: EntryKeyCreated, Key: &planted}, "")
	a := startServer(t, strg, Config{SigningKey: signing})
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
	signing, _ := testSigningKey(t)
	cfg := Config{SigningKey: signing}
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
	signing, _ := testSigningKey(t)
	cfg := Config{SigningKey: signing}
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

func TestAccessLogRotation(t *testing.T) {
	ctx := context.Background()
	key1, pub1 := testSigningKey(t)
	key2, pub2 := testSigningKey(t)
	strg := newStorage(t)
	a := startServer(t, strg, Config{SigningKey: key1})
	_, token, err := a.Keys().Create(ctx, NewKeyRequest{Name: "sdk", Access: AccessRead}, "admin@example.com")
	if err != nil {
		t.Fatal(err)
	}

	// The new key alone cannot check what the old one signed.
	if p := startServer(t, strg, Config{SigningKey: key2}).AccessLog().Problem(); p == nil || p.Reason != "signature" || p.Seq != 1 {
		t.Errorf("Problem with only the new key = %+v, want a signature failure at entry 1", p)
	}

	// A rolling rotation first has every server accept the new key while
	// still signing with the old one ...
	rolling := startServer(t, strg, Config{SigningKey: key1, PreviousSigningKeys: []string{pub2}})

	// ... then signs with the new key, the old one listed: realm checks
	// with both, and signs a checkpoint with the new key, which the servers
	// still signing with the old key accept.
	b := startServer(t, strg, Config{SigningKey: key2, PreviousSigningKeys: []string{pub1}})
	if p := b.AccessLog().Problem(); p != nil {
		t.Fatalf("Problem while rotating = %+v", p)
	}
	page := logOf(t, b)
	if got, want := kinds(page)[:2], []string{"configLoaded", "checkpoint:rotated"}; !slices.Equal(got, want) {
		t.Errorf("newest entries = %v, want %v", kinds(page), want)
	}
	newKey := page.Entries[0].SignedBy
	if cp := page.Entries[1]; cp.SignedBy != newKey || newKey == page.Entries[len(page.Entries)-1].SignedBy {
		t.Errorf("the checkpoint is signed by %q, the newest entry by %q, the first by %q", cp.SignedBy, newKey, page.Entries[len(page.Entries)-1].SignedBy)
	}

	if p := refreshed(t, rolling).Problem(); p != nil {
		t.Errorf("a server still signing with the old key: Problem = %+v", p)
	}
	if _, _, err := rolling.Keys().Create(ctx, NewKeyRequest{Name: "mid-rotation", Access: AccessRead}, "admin@example.com"); err != nil {
		t.Errorf("Create on a server still signing with the old key: %v", err)
	}

	// Once every server signs with the new key, one more start with the old
	// key still listed signs a checkpoint over what the old key signed
	// last; then the old key can go.
	startServer(t, strg, Config{SigningKey: key2, PreviousSigningKeys: []string{pub1}})
	c := startServer(t, strg, Config{SigningKey: key2})
	if p := c.AccessLog().Problem(); p != nil {
		t.Errorf("Problem after the old key is gone = %+v", p)
	}
	if _, err := c.Keys().Verify(ctx, token); err != nil {
		t.Errorf("a key created before the rotation: %v", err)
	}
}

func TestAccessLogUpgrade(t *testing.T) {
	ctx := context.Background()
	oldKey := `{"id":"0123456789abcdef","name":"old","access":"write","path":"/","createdAt":"2026-01-02T03:04:05Z","createdBy":"admin@example.com","hash":"` + hashSecret("s") + `"}`
	token := TokenPrefix + "0123456789abcdef_s"
	storeKeysDocument := func(t *testing.T, strg storage.Storage, doc string) {
		t.Helper()
		if err := strg.Put(ctx, storage.StorageEntry{Key: keysKey, Value: []byte(doc)}); err != nil {
			t.Fatal(err)
		}
	}
	keysDocument := func(t *testing.T, strg storage.Storage) map[string]Key {
		t.Helper()
		keys := map[string]Key{}
		if _, err := storage.ReadJSON(ctx, strg, keysKey, &keys); err != nil {
			t.Fatal(err)
		}
		return keys
	}

	t.Run("without a signing key, keys move into the log", func(t *testing.T) {
		strg := newStorage(t)
		storeKeysDocument(t, strg, `{"0123456789abcdef":`+oldKey+`}`)
		a := startServer(t, strg, Config{})
		old, err := a.Keys().Verify(ctx, token)
		if err != nil || old.Delegate {
			// stored before delegate keys existed, it is not one
			t.Fatalf("Verify(a key from before the log) = %+v, %v", old, err)
		}
		page := logOf(t, a)
		first := page.Entries[len(page.Entries)-1]
		if first.Seq != 1 || first.Kind != EntryCheckpoint || first.Reason != CheckpointImported || first.SignedBy != "" ||
			first.State == nil || first.State.Keys["0123456789abcdef"].Name != "old" {
			t.Errorf("first entry = %+v, want an unsigned checkpoint importing the old key", first)
		}

		// Older replicas still read the keys document, kept current on
		// every change.
		created, _, err := a.Keys().Create(ctx, NewKeyRequest{Name: "new", Access: AccessRead}, "admin@example.com")
		if err != nil {
			t.Fatal(err)
		}
		if err := a.Keys().Revoke(ctx, "0123456789abcdef", "admin@example.com"); err != nil {
			t.Fatal(err)
		}
		doc := keysDocument(t, strg)
		if _, ok := doc["0123456789abcdef"]; ok || doc[created.ID].Hash == "" || len(doc) != 1 {
			t.Errorf("keys document = %+v, want only the new key, with its hash", doc)
		}

		// Once the log exists, the keys document is never read.
		storeKeysDocument(t, strg, `{"feedfacefeedface":{"id":"feedfacefeedface","name":"planted","access":"write","path":"/","hash":"`+hashSecret("s")+`"}}`)
		if _, err := startServer(t, strg, Config{}).Keys().Verify(ctx, plantedToken); err == nil {
			t.Error("a key written to the keys document after the upgrade is accepted")
		}
	})

	t.Run("with a signing key, unsigned keys need adopting", func(t *testing.T) {
		signing, _ := testSigningKey(t)
		strg := newStorage(t)
		storeKeysDocument(t, strg, `{"0123456789abcdef":`+oldKey+`}`)
		a := startServer(t, strg, Config{SigningKey: signing})
		if p := a.AccessLog().Problem(); p == nil || p.Reason != "signature" || p.Seq != 1 || !strings.Contains(p.Message, "adoptUnsigned") {
			t.Errorf("Problem = %+v, want entry 1 unsigned, naming adoptUnsigned", p)
		}
		if _, err := a.Keys().Verify(ctx, token); err == nil {
			t.Error("an unsigned key is accepted")
		}
		// a refused change points to adoptUnsigned, and says a repair discards
		if _, _, err := a.Keys().Create(ctx, NewKeyRequest{Name: "x", Access: AccessRead}, "admin@example.com"); err == nil ||
			!strings.Contains(err.Error(), "adoptUnsigned") || !strings.Contains(err.Error(), "Otherwise, an admin must repair") || !strings.Contains(err.Error(), "discards") {
			t.Errorf("Create = %v, want it refused, pointing to adoptUnsigned before a repair", err)
		}

		b := startServer(t, strg, Config{SigningKey: signing, AdoptUnsigned: true})
		if p := b.AccessLog().Problem(); p != nil {
			t.Fatalf("Problem after adopting = %+v", p)
		}
		page := logOf(t, b)
		var adopted *LoggedEntry
		for i := range page.Entries {
			if page.Entries[i].Reason == CheckpointAdopted {
				adopted = &page.Entries[i]
			}
		}
		if adopted == nil || adopted.SignedBy == "" || adopted.State == nil || adopted.State.Keys["0123456789abcdef"].Name != "old" {
			t.Fatalf("entries = %v, want a signed checkpoint adopting the old key", kinds(page))
		}
		for name, srv := range map[string]*Authenticator{"adopting": b, "running": a} {
			refreshed(t, srv)
			if _, err := srv.Keys().Verify(ctx, token); err != nil {
				t.Errorf("%s server: the adopted key: %v", name, err)
			}
		}

		// adoptUnsigned cannot be left on.
		if _, err := New(ctx, Config{AdminKey: testAdminKey, SigningKey: signing, AdoptUnsigned: true}, strg); err == nil || !strings.Contains(err.Error(), "adoptUnsigned") {
			t.Errorf("starting again with adoptUnsigned: %v, want it refused", err)
		}
		c := startServer(t, strg, Config{SigningKey: signing})
		if _, _, err := c.Keys().Create(ctx, NewKeyRequest{Name: "after", Access: AccessRead}, "admin@example.com"); err != nil {
			t.Errorf("Create after adopting: %v", err)
		}
	})
}

func TestAccessLogCheckpoints(t *testing.T) {
	defer func(n uint64) { checkpointEvery = n }(checkpointEvery)
	checkpointEvery = 3
	ctx := context.Background()
	signing, _ := testSigningKey(t)
	cfg := Config{SigningKey: signing}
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

func TestAccessLogUnsigned(t *testing.T) {
	ctx := context.Background()
	strg := newStorage(t)
	a := startServer(t, strg, Config{})
	if _, _, err := a.Keys().Create(ctx, NewKeyRequest{Name: "sdk", Access: AccessRead}, "admin@example.com"); err != nil {
		t.Fatal(err)
	}
	page := logOf(t, a)
	if page.Signed || page.Entries[0].SignedBy != "" {
		t.Errorf("page = signed %v, newest signed by %q, want nothing signed", page.Signed, page.Entries[0].SignedBy)
	}
	if _, err := a.AccessLog().Repair(ctx, "admin@example.com"); !errors.Is(err, ErrNothingToRepair) {
		t.Errorf("Repair = %v, want ErrNothingToRepair", err)
	}

	// Nothing is checked: whoever can write the storage can add a key, as
	// before the log.
	writeEntry(t, strg, Entry{Seq: 3, Time: time.Now(), Actor: "attacker", Kind: EntryKeyCreated, Key: &planted}, "")
	for name, srv := range map[string]*Authenticator{"running": a, "started after": startServer(t, strg, Config{})} {
		if p := refreshed(t, srv).Problem(); p != nil {
			t.Errorf("%s server: Problem = %+v", name, p)
		}
		if _, err := srv.Keys().Verify(ctx, plantedToken); err != nil {
			t.Errorf("%s server: the stored key: %v", name, err)
		}
	}
}

func TestSigningKeyConfig(t *testing.T) {
	signing, _ := testSigningKey(t)
	_, otherPublic := testSigningKey(t)
	t.Setenv("REALM_TEST_SIGNING_KEY", signing)
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		modify func(*Config)
		err    string
	}{
		{"none", func(c *Config) {}, ""},
		{"signing key", func(c *Config) { c.SigningKey = signing }, ""},
		{"from the environment", func(c *Config) { c.SigningKey = "${REALM_TEST_SIGNING_KEY}" }, ""},
		{"unset in the environment", func(c *Config) { c.SigningKey = "${REALM_TEST_UNSET}" }, "auth.signingKey"},
		{"not PEM", func(c *Config) { c.SigningKey = "not a key" }, "auth.signingKey"},
		{"RSA", func(c *Config) { c.SigningKey = pemOf(t, rsaKey) }, "P-256"},
		{"P-384", func(c *Config) { c.SigningKey = pemOf(t, p384) }, "P-256"},
		{"a public key", func(c *Config) { c.SigningKey = otherPublic }, "auth.signingKey"},
		{"previous keys", func(c *Config) { c.SigningKey = signing; c.PreviousSigningKeys = []string{otherPublic} }, ""},
		{"previous keys without a signing key", func(c *Config) { c.PreviousSigningKeys = []string{otherPublic} }, "previousSigningKeys"},
		{"a private key among previous keys", func(c *Config) { c.SigningKey = signing; c.PreviousSigningKeys = []string{signing} }, "previousSigningKeys"},
		{"a P-384 previous key", func(c *Config) {
			c.SigningKey = signing
			c.PreviousSigningKeys = []string{publicPEM(t, &p384.PublicKey)}
		}, "P-256"},
		{"adoptUnsigned without a signing key", func(c *Config) { c.AdoptUnsigned = true }, "adoptUnsigned"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := Config{AdminKey: testAdminKey}
			tt.modify(&c)
			err := c.validate()
			if tt.err == "" {
				if err != nil {
					t.Fatalf("validate = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.err) {
				t.Fatalf("validate = %v, want an error naming %q", err, tt.err)
			}
			// an error never shows a key
			if strings.Contains(err.Error(), "KEY-----") || strings.Contains(err.Error(), "MIG") {
				t.Errorf("the error shows a key: %v", err)
			}
		})
	}
}

// TestAccessLogCurrentProblem checks that CurrentProblem reads the log
// again once this server's view is a few seconds old, and not before.
func TestAccessLogCurrentProblem(t *testing.T) {
	signing, _ := testSigningKey(t)
	strg := newStorage(t)
	a := startServer(t, strg, Config{SigningKey: signing})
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

	// an unsigned log has no problem to find, so it is never read for one
	u := startServer(t, newStorage(t), Config{}).AccessLog()
	age(u, time.Hour)
	before := u.view.Load()
	if p := u.CurrentProblem(ctx); p != nil || u.view.Load() != before {
		t.Errorf("CurrentProblem of an unsigned log = %+v, read again: %v", p, u.view.Load() != before)
	}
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

// TestAccessLogWaitersShareAFailedRead: requests that wait for a read of
// the log that fails are told of its failure, rather than each reading the
// failing storage again in turn.
func TestAccessLogWaitersShareAFailedRead(t *testing.T) {
	ctx := context.Background()
	private, _ := testSigningKey(t)
	strg := newStorage(t)
	l := startServer(t, strg, Config{SigningKey: private}).AccessLog()
	failing := &failingGets{Storage: strg}
	l.strg = failing
	age(l, time.Hour)

	l.mu.Lock()
	errs := make(chan error, 3)
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			_, err := l.refreshIfOlder(ctx, keyRefreshInterval, true)
			errs <- err
		})
	}
	time.Sleep(50 * time.Millisecond) // until each waits for the lock
	l.mu.Unlock()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err == nil {
			t.Error("a waiter read a failing log without an error")
		}
	}
	if n := failing.gets.Load(); n != 1 {
		t.Errorf("reads of the failing log = %d, want 1", n)
	}
}
