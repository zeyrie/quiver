// Package authtest builds a sign-in service on a fresh test database, with a fake clock, a mailer that keeps what it
// sends, and a log that tests can search for leaked secrets.
package authtest

import (
	"bytes"
	"context"
	"crypto/rand"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"github.com/zeyrie/gokit/clock"
	"github.com/zeyrie/gokit/ids"
	"github.com/zeyrie/gokit/mail"

	"github.com/zeyrie/quiver/internal/auth"
	"github.com/zeyrie/quiver/internal/authkeys"
	"github.com/zeyrie/quiver/internal/events"
	"github.com/zeyrie/quiver/internal/keyring"
	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/store/storetest"
)

// Start is where the fake clock starts: the middle of a TOTP step.
var Start = time.Date(2026, 12, 25, 9, 0, 15, 0, time.UTC)

// PublicURL is the test server's public URL.
var PublicURL = &url.URL{Scheme: "https", Host: "quiver.example.com"}

// Fixture is a sign-in service with everything a test needs to drive it.
type Fixture struct {
	T      testing.TB
	Store  *store.Store
	Clock  *clock.Fake
	Auth   *auth.Service
	Mailer *Mailer
	Keys   *keyring.Keyring
	Logs   *SyncBuffer
	Logger *slog.Logger
}

// New returns a Fixture on a fresh database. It skips the test without QUIVER_TEST_DATABASE_URL.
func New(t testing.TB) *Fixture {
	t.Helper()
	return NewWithConns(t, 0)
}

// NewWithConns is New with a pool of up to conns database connections (0: the default), for concurrency tests.
func NewWithConns(t testing.TB, conns int) *Fixture {
	t.Helper()
	return newFixture(t, conns, nil)
}

// NewWith is New with a function that changes the service's options before it is built (for example to set
// NewAccount).
func NewWith(t testing.TB, tune func(*auth.Options)) *Fixture {
	t.Helper()
	return newFixture(t, 0, tune)
}

func newFixture(t testing.TB, conns int, tune func(*auth.Options)) *Fixture {
	t.Helper()
	if conns <= 0 {
		conns = 4
	}
	st := storetest.NewWithConns(t, conns)
	c := clock.NewFake(Start)
	kek := make([]byte, authkeys.KeySize)
	if _, err := rand.Read(kek); err != nil {
		t.Fatal(err)
	}
	v, err := authkeys.New(authkeys.Key{Version: 1, Bytes: kek})
	if err != nil {
		t.Fatal(err)
	}
	logs := &SyncBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	mailer := &Mailer{}
	keys := keyring.New(v, c)
	opts := auth.Options{
		Store: st, Clock: c, IDs: ids.V7{}, Random: rand.Reader, Events: events.NewRecorder(c), Keys: keys,
		PublicURL: PublicURL, Mailer: mailer, Logger: logger,
		Argon2: auth.Argon2Params{Memory: 64, Time: 1, Threads: 1}, // cheap: tests hash many codes
	}
	if tune != nil {
		tune(&opts)
	}
	svc, err := auth.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Wait)
	return &Fixture{T: t, Store: st, Clock: c, Auth: svc, Mailer: mailer, Keys: keys, Logs: logs, Logger: logger}
}

// Token returns the token in a link's fragment.
func Token(t testing.TB, link string) string {
	t.Helper()
	_, token, ok := strings.Cut(link, "#token=")
	if !ok || token == "" {
		t.Fatalf("no token in link %q", link)
	}
	return token
}

// Code returns the TOTP code for secret at the fixture's current time.
func (f *Fixture) Code(secret string) string {
	f.T.Helper()
	code, err := totp.GenerateCodeCustom(secret, f.Clock.Now(), totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
	if err != nil {
		f.T.Fatal(err)
	}
	return code
}

// NextStep moves the clock to the next TOTP step, so a new code can be used.
func (f *Fixture) NextStep() { f.Clock.Advance(30 * time.Second) }

// SetUp is a user who finished setup: their TOTP secret, recovery codes and signed-in session.
type SetUp struct {
	User          auth.User
	Secret        string
	RecoveryCodes []string
	Session       auth.Started
}

// CreateAndSetUp creates a user (the owner if owner is true) and goes through their setup link.
func (f *Fixture) CreateAndSetUp(username, email string, owner bool) SetUp {
	f.T.Helper()
	ctx := context.Background()
	create := f.Auth.CreateMember
	if owner {
		create = f.Auth.CreateOwner
	}
	created, err := create(ctx, username, email)
	if err != nil {
		f.T.Fatalf("create %s: %v", username, err)
	}
	pending, err := f.Auth.ConfirmLink(ctx, Token(f.T, created.SetupLink), auth.Client{})
	if err != nil {
		f.T.Fatalf("confirm setup link: %v", err)
	}
	secret, codes, started := f.FinishSetup(pending.Token)
	return SetUp{User: created.User, Secret: secret, RecoveryCodes: codes, Session: started}
}

// FinishSetup sets up TOTP for a session at StageTOTPSetup.
func (f *Fixture) FinishSetup(token string) (string, []string, auth.Started) {
	f.T.Helper()
	ctx := context.Background()
	enrollment, err := f.Auth.BeginTOTPSetup(ctx, token)
	if err != nil {
		f.T.Fatalf("begin TOTP setup: %v", err)
	}
	result, err := f.Auth.ConfirmTOTPSetup(ctx, token, f.Code(enrollment.Secret))
	if err != nil {
		f.T.Fatalf("confirm TOTP setup: %v", err)
	}
	f.NextStep()
	return enrollment.Secret, result.RecoveryCodes, result.Started
}

// SignIn signs in with a magic link and a TOTP code.
func (f *Fixture) SignIn(email, secret string) auth.Started {
	f.T.Helper()
	ctx := context.Background()
	if err := f.Auth.RequestMagicLink(ctx, email, auth.Client{}); err != nil {
		f.T.Fatal(err)
	}
	f.Auth.Wait()
	msg, ok := f.Mailer.Last(email)
	if !ok {
		f.T.Fatalf("no email to %s", email)
	}
	pending, err := f.Auth.ConfirmLink(ctx, Token(f.T, LinkIn(msg.Text)), auth.Client{})
	if err != nil {
		f.T.Fatalf("confirm link: %v", err)
	}
	started, err := f.Auth.VerifyTOTP(ctx, pending.Token, f.Code(secret))
	if err != nil {
		f.T.Fatalf("verify TOTP: %v", err)
	}
	f.NextStep()
	return started
}

// LinkIn returns the first link in an email's text.
func LinkIn(text string) string {
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "https://") || strings.HasPrefix(line, "http://") {
			return line
		}
	}
	return ""
}

// Mailer keeps the messages it is given.
type Mailer struct {
	mu    sync.Mutex
	sent  []mail.Message
	panic bool
	block chan struct{}
}

// Send implements mail.Mailer.
func (m *Mailer) Send(ctx context.Context, msg mail.Message) error {
	m.mu.Lock()
	if m.panic {
		m.mu.Unlock()
		panic("mail driver broke while sending: " + msg.Text)
	}
	block := m.block
	m.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, msg)
	return nil
}

// Block makes sends wait until Unblock is called or their context ends, as a stuck mail API would.
func (m *Mailer) Block() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.block == nil {
		m.block = make(chan struct{})
	}
}

// Unblock releases sends blocked by Block and stops blocking later ones.
func (m *Mailer) Unblock() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.block != nil {
		close(m.block)
		m.block = nil
	}
}

// PanicOnSend makes every later Send panic, with the message in the panic value, as a broken driver might.
func (m *Mailer) PanicOnSend() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.panic = true
}

// Sent returns every message so far.
func (m *Mailer) Sent() []mail.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]mail.Message(nil), m.sent...)
}

// Last returns the last message to address.
func (m *Mailer) Last(address string) (mail.Message, bool) {
	sent := m.Sent()
	for i := len(sent) - 1; i >= 0; i-- {
		if sent[i].To == address {
			return sent[i], true
		}
	}
	return mail.Message{}, false
}

// SyncBuffer is a bytes.Buffer that is safe for concurrent writes (the mailer logs from its own goroutine).
type SyncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *SyncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *SyncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// AssertNoLeak fails the test if text contains any of the secrets.
func AssertNoLeak(t testing.TB, where, text string, secrets ...string) {
	t.Helper()
	for _, s := range secrets {
		if s != "" && strings.Contains(text, s) {
			t.Errorf("%s leaks a secret (%d characters long)", where, len(s))
		}
	}
}
