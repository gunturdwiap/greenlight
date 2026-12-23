package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-migrate/migrate"
	"github.com/golang-migrate/migrate/database/postgres"
	_ "github.com/golang-migrate/migrate/source/file"
	"github.com/gunturdwiap/greenlight/internal/data"
	_ "github.com/lib/pq"
)

var sharedDB *sql.DB

func TestMain(m *testing.M) {
	code, err := runTests(m)
	if err != nil {
		fmt.Fprintf(os.Stderr, "test setup failed: %v\n", err)
		os.Exit(1)
	}
	os.Exit(code)
}

func runTests(m *testing.M) (int, error) {
	dsn := os.Getenv("TEST_DB_DSN")
	if dsn == "" {
		return 0, nil
	}

	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return 0, fmt.Errorf("open db: %w", err)
	}
	defer func() { _ = db.Close() }() // runs when runTests returns

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := db.PingContext(ctx); err != nil {
		return 0, fmt.Errorf("ping db: %w", err)
	}

	driver, err := postgres.WithInstance(db, &postgres.Config{})
	if err != nil {
		return 0, fmt.Errorf("postgres driver: %w", err)
	}

	migrator, err := migrate.NewWithDatabaseInstance(
		"file://../../migrations",
		"postgres", driver,
	)
	if err != nil {
		return 0, fmt.Errorf("init migrator: %w", err)
	}
	defer func() {
		_, _ = migrator.Close()
	}()

	if err := migrator.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return 0, fmt.Errorf("run migrations: %w", err)
	}

	sharedDB = db
	return m.Run(), nil
}

type sentMail struct {
	recipient    string
	templateFile string
	data         any
}

type mockMailer struct {
	mu   sync.Mutex
	sent []sentMail
}

func (m *mockMailer) Send(recipient string, templateFile string, data any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, sentMail{recipient, templateFile, data})
	return nil
}

func (m *mockMailer) last(t *testing.T) sentMail {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.sent) == 0 {
		t.Fatal("expected at least one email to be sent")
	}
	return m.sent[len(m.sent)-1]
}

// wrap so we can access the mock mailer last method
type testApplication struct {
	*application
	mailer *mockMailer
}

func newTestApplication(t *testing.T) *testApplication {
	if sharedDB == nil {
		t.Skip("sharedDB not initialized (TEST_DB_DSN unset)")
	}

	tx, err := sharedDB.Begin()
	if err != nil {
		t.Fatalf("begin test db tx: %v", err)
	}
	mailer := &mockMailer{}
	app := &application{
		config: config{
			env: "testing",
		},
		logger: slog.New(slog.DiscardHandler),
		models: data.NewModels(tx),
		mailer: mailer,
	}

	t.Cleanup(func() {
		app.wg.Wait()
		if err := tx.Rollback(); err != nil {
			t.Errorf("rollback test db tx: %v", err)
		}
	})

	return &testApplication{
		application: app,
		mailer:      mailer,
	}
}

func (app *testApplication) createTestUser(t *testing.T, activated bool) *data.User {
	t.Helper()

	now := time.Now().UnixNano()
	user := &data.User{
		Name:      fmt.Sprintf("user-%d", now),
		Email:     uniqueEmail(),
		Activated: activated,
	}
	if err := user.Password.Set("pa55word"); err != nil {
		t.Fatal(err)
	}

	if err := app.models.Users.Insert(user); err != nil {
		t.Fatal(err)
	}

	return user
}

func (app *testApplication) createTestToken(t *testing.T, userID int64, ttl time.Duration, scope string) *data.Token {
	t.Helper()

	token, err := app.models.Tokens.New(userID, ttl, scope)
	if err != nil {
		t.Fatal(err)
	}

	return token
}

func (app *testApplication) createTestPermissions(t *testing.T, userID int64, codes ...string) {
	t.Helper()

	err := app.models.Permissions.AddForUser(userID, codes...)
	if err != nil {
		t.Fatal(err)
	}
}

func (app *testApplication) createTestMovie(t *testing.T) *data.Movie {
	t.Helper()

	movie := &data.Movie{
		Title:   "John Wick",
		Year:    2014,
		Runtime: data.Runtime(101),
		Genres:  []string{"action", "crime"},
	}
	err := app.models.Movies.Insert(movie)
	if err != nil {
		t.Fatal(err)
	}

	return movie
}

type testServer struct {
	*httptest.Server
}

func newTestServer(t *testing.T, h http.Handler) *testServer {
	t.Helper()

	s := httptest.NewServer(h)
	t.Cleanup(s.Close)

	return &testServer{s}
}

func (ts *testServer) get(t *testing.T, urlPath string, headers http.Header) (int, http.Header, string) {
	t.Helper()

	r, err := http.NewRequest(http.MethodGet, ts.URL+urlPath, nil)
	if err != nil {
		t.Fatal(err)
	}

	maps.Copy(r.Header, headers)

	rs, err := ts.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}

	defer rs.Body.Close()
	body, err := io.ReadAll(rs.Body)
	if err != nil {
		t.Fatal(err)
	}

	return rs.StatusCode, rs.Header, string(body)
}

func (ts *testServer) sendJSON(t *testing.T, method, urlPath string, data any, headers http.Header) (int, http.Header, string) {
	t.Helper()

	var buf bytes.Buffer
	err := json.MarshalWrite(&buf, data)
	if err != nil {
		t.Fatal(err)
	}

	r, err := http.NewRequest(method, ts.URL+urlPath, &buf)
	if err != nil {
		t.Fatal(err)
	}
	maps.Copy(r.Header, headers)

	r.Header.Set("Content-Type", "application/json")

	rs, err := ts.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Body.Close()

	body, err := io.ReadAll(rs.Body)
	if err != nil {
		t.Fatal(err)
	}

	return rs.StatusCode, rs.Header, string(body)
}

func (ts *testServer) postJSON(t *testing.T, urlPath string, data any, headers http.Header) (int, http.Header, string) {
	t.Helper()
	return ts.sendJSON(t, http.MethodPost, urlPath, data, headers)
}

func (ts *testServer) putJSON(t *testing.T, urlPath string, data any, headers http.Header) (int, http.Header, string) {
	t.Helper()
	return ts.sendJSON(t, http.MethodPut, urlPath, data, headers)
}

func (ts *testServer) patchJSON(t *testing.T, urlPath string, data any, headers http.Header) (int, http.Header, string) {
	t.Helper()
	return ts.sendJSON(t, http.MethodPatch, urlPath, data, headers)
}

func (ts *testServer) delete(t *testing.T, urlPath string, headers http.Header) (int, http.Header, string) {
	t.Helper()
	return ts.sendJSON(t, http.MethodDelete, urlPath, nil, headers)
}

var emailSeq atomic.Uint64

func uniqueEmail() string {
	return fmt.Sprintf("test-%d-%d@example.com", time.Now().UnixNano(), emailSeq.Add(1))
}
