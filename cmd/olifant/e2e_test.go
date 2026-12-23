package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jigsmiths/pgolifant/internal/db"
	"github.com/jigsmiths/pgolifant/internal/mask"
	"github.com/jigsmiths/pgolifant/internal/store"
)

const password = `pass:w\ord 'x'`

var server struct {
	port       string
	rootCert   string
	olifant    string
	psql       string
	skipReason string
}

func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	dir, err := os.MkdirTemp("", "olifant-test")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()

	bin := findPostgres()
	if bin == "" {
		server.skipReason = "no PostgreSQL server found; set OLIFANT_TEST_PGBIN to its bin folder"
		return m.Run()
	}
	stop, err := startServer(dir, bin)
	if err != nil {
		fmt.Fprintln(os.Stderr, "starting PostgreSQL:", err)
		return 1
	}
	defer stop()
	return m.Run()
}

// findPostgres looks for a folder with the server itself, because libpq has initdb without it.
func findPostgres() string {
	dirs := []string{os.Getenv("OLIFANT_TEST_PGBIN")}
	for _, pattern := range []string{
		"/opt/homebrew/opt/postgresql@*/bin", "/usr/local/opt/postgresql@*/bin", "/usr/lib/postgresql/*/bin",
	} {
		found, _ := filepath.Glob(pattern)
		dirs = append(dirs, found...)
	}
	dirs = append(dirs, filepath.SplitList(os.Getenv("PATH"))...)
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		complete := true
		for _, name := range []string{"postgres", "initdb", "pg_ctl", "psql"} {
			if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
				complete = false
			}
		}
		if complete {
			return dir
		}
	}
	return ""
}

func startServer(dir, bin string) (stop func(), err error) {
	server.psql = cmp.Or(os.Getenv("OLIFANT_TEST_PSQL"), filepath.Join(bin, "psql"))
	server.olifant = filepath.Join(dir, "olifant")
	if err := command("go", "build", "-o", server.olifant, "."); err != nil {
		return nil, err
	}

	data := filepath.Join(dir, "data")
	passwordFile := filepath.Join(dir, "password")
	if err := os.WriteFile(passwordFile, []byte(password), 0o600); err != nil {
		return nil, err
	}
	if err := command(filepath.Join(bin, "initdb"), "-D", data, "-U", "postgres", "--pwfile", passwordFile,
		"-A", "scram-sha-256", "-E", "UTF8", "--locale=C"); err != nil {
		return nil, err
	}
	if err := writeCert(data); err != nil {
		return nil, err
	}
	server.rootCert = filepath.Join(data, "server.crt")

	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	server.port = fmt.Sprint(free.Addr().(*net.TCPAddr).Port)
	if err := free.Close(); err != nil {
		return nil, err
	}

	conf := fmt.Sprintf("listen_addresses='127.0.0.1'\nport=%s\nunix_socket_directories=''\nssl=on\nfsync=off\n", server.port)
	if err := os.WriteFile(filepath.Join(data, "postgresql.auto.conf"), []byte(conf), 0o600); err != nil {
		return nil, err
	}
	hba := "hostssl all all 127.0.0.1/32 scram-sha-256\n"
	if err := os.WriteFile(filepath.Join(data, "pg_hba.conf"), []byte(hba), 0o600); err != nil {
		return nil, err
	}
	pgCtl := filepath.Join(bin, "pg_ctl")
	if err := command(pgCtl, "-D", data, "-l", filepath.Join(dir, "log"), "-w", "start"); err != nil {
		return nil, err
	}
	return func() { _ = command(pgCtl, "-D", data, "-m", "immediate", "stop") }, nil
}

func command(name string, args ...string) error {
	if output, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w\n%s", name, err, output)
	}
	return nil
}

func writeCert(dir string) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	template := x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "olifant test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		DNSNames: []string{"localhost"}, IsCA: true, BasicConstraintsValid: true,
	}
	cert, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		return err
	}
	keyBytes, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	return errors.Join(
		os.WriteFile(filepath.Join(dir, "server.crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}), 0o600),
		os.WriteFile(filepath.Join(dir, "server.key"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyBytes}), 0o600),
	)
}

type session struct {
	t    *testing.T
	home string
	env  []string
}

func newSession(t *testing.T) *session {
	t.Helper()
	if server.skipReason != "" {
		t.Skip(server.skipReason)
	}
	t.Parallel()
	home := t.TempDir()
	s := &session{t: t, home: home, env: []string{
		"HOME=" + home, "PATH=" + os.Getenv("PATH"), "OLIFANT_PSQL=" + server.psql,
		"PGHOST=localhost", "PGHOSTADDR=127.0.0.1", "PGPORT=" + server.port, "PGUSER=postgres", "PGDATABASE=postgres",
	}}
	line := "localhost:*:*:postgres:" + strings.NewReplacer(`\`, `\\`, `:`, `\:`).Replace(password) + "\n"
	if err := os.WriteFile(filepath.Join(home, ".pgpass"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	return s
}

type result struct {
	stdout, stderr string
	code           int
}

func (s *session) exec(name string, args ...string) result {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = s.env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		s.t.Fatal(err)
	}
	return result{stdout.String(), stderr.String(), cmd.ProcessState.ExitCode()}
}

func (s *session) olifant(args ...string) result {
	s.t.Helper()
	return s.exec(server.olifant, args...)
}

func (s *session) mustOlifant(args ...string) result {
	s.t.Helper()
	r := s.olifant(args...)
	if r.code != 0 {
		s.t.Fatalf("olifant %q: exit %d\n%s", args, r.code, r.stderr)
	}
	return r
}

func (s *session) runs() []store.Run {
	s.t.Helper()
	conn, err := db.Connect(filepath.Join(s.home, ".local", "share", "olifant", "history.db"))
	if err != nil {
		s.t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	runs, err := store.New(conn).List(context.Background(), store.Filter{Limit: 100, IncludeCatalog: true})
	if err != nil {
		s.t.Fatal(err)
	}
	slices.Reverse(runs)
	return runs
}

func (s *session) onlyRun() store.Run {
	s.t.Helper()
	runs := s.runs()
	if len(runs) != 1 {
		s.t.Fatalf("got %d runs: %+v", len(runs), runs)
	}
	return runs[0]
}

func TestOutputIsPsqls(t *testing.T) {
	s := newSession(t)
	for _, args := range [][]string{
		{"-c", "select 'a' as x, 2 as y"},
		{"-XAt", "-c", "select generate_series(1, 50000)"},
		{"-c", "select 1/0"},
		{"-c", "selec"},
		{"-v", "ON_ERROR_STOP=1", "-c", `\d`, "-c", "select * from nowhere", "-c", "select 1"},
		{"-c", "do $$ begin raise notice 'hello'; end $$"},
		{"-c", "copy (select 1, 'x') to stdout"},
		{"-l"},
		{"--version"},
	} {
		want := s.exec(server.psql, args...)
		got := s.olifant(append([]string{"psql", "--no-summary"}, args...)...)
		if got != want {
			t.Errorf("%q\n got %+v\nwant %+v", args, got, want)
		}
	}
}

func TestQueryIsSavedWithoutValues(t *testing.T) {
	s := newSession(t)
	s.mustOlifant("psql", "--note", "first try", "-c", "select 'secret' as a -- secret\n where 1 = 1")
	r := s.onlyRun()
	if r.SQL != "select ? as a\n where ? = ?" || r.Rows.Int64 != 1 || !r.ReadOnly || r.Note != "first try" ||
		r.Target != "localhost:"+server.port || r.Database != "postgres" || r.User != "postgres" || r.Source != sourceUser {
		t.Errorf("got %+v", r)
	}

	files, err := filepath.Glob(filepath.Join(s.home, ".local", "share", "olifant", "*"))
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte("secret")) {
			t.Errorf("%s holds a value from the query", f)
		}
	}
}

func TestKeepValues(t *testing.T) {
	s := newSession(t)
	s.mustOlifant("psql", "--keep-values", "-c", "select 'kept'")
	if r := s.onlyRun(); r.SQL != "select 'kept'" || !r.KeepsValues {
		t.Errorf("got %+v", r)
	}
}

func TestReadOnlyUnlessWrite(t *testing.T) {
	s := newSession(t)
	const create = "create table read_only_test (a int)"
	for _, args := range [][]string{
		{"psql", "-c", create},
		{"psql", "-c", create, "options='-c default_transaction_read_only=off'"},
	} {
		if r := s.olifant(args...); r.code == 0 || !strings.Contains(r.stderr, "read-only transaction") {
			t.Errorf("%q: %+v", args, r)
		}
	}
	s.mustOlifant("psql", "--write", "-c", create, "-c", "drop table read_only_test")

	runs := s.runs()
	if len(runs) != 4 || runs[0].ErrorCode != "25006" || !runs[0].ReadOnly || runs[2].ReadOnly {
		t.Errorf("got %+v", runs)
	}
}

func TestReadOnlyStaysOnAfterReconnect(t *testing.T) {
	s := newSession(t)
	r := s.mustOlifant("psql", "-XAt", "-c", `\connect template1`, "-c", "show transaction_read_only", "-c", "select current_database()")
	if !strings.Contains(r.stdout, "on\ntemplate1\n") {
		t.Errorf("got %q", r.stdout)
	}
	if last := s.runs()[1]; last.Database != "template1" {
		t.Errorf("got %+v", last)
	}
}

func TestTimeout(t *testing.T) {
	s := newSession(t)
	if r := s.olifant("psql", "--timeout", "100ms", "-c", "select pg_sleep(30)"); r.code == 0 {
		t.Errorf("got %+v", r)
	}
	if r := s.onlyRun(); r.ErrorCode != "57014" || r.DurationMS > 10_000 {
		t.Errorf("got %+v", r)
	}
	if r := s.mustOlifant("psql", "--no-timeout", "-XAt", "-c", "show statement_timeout"); r.stdout != "0\n" {
		t.Errorf("got %q", r.stdout)
	}
}

func TestPlanIsSavedAndCompared(t *testing.T) {
	s := newSession(t)
	explain := func(name string) result {
		return s.mustOlifant("psql", "-c", "explain (analyze) select * from pg_class where relname = '"+name+"'")
	}
	if r := explain("secret\nname"); r.stderr != "" {
		t.Errorf("the first run had something to compare with: %s", r.stderr)
	}
	r := s.onlyRun()
	if r.Kind != mask.Analyze || !r.ExecutionMS.Valid || strings.Contains(r.Plan, "secret") || strings.Contains(r.Plan, "name'") ||
		!strings.Contains(r.Plan, "(relname = ?::name)") || !strings.Contains(r.Plan, "cost=") {
		t.Errorf("got %+v", r)
	}
	if r := explain("other"); !strings.Contains(r.stderr, "olifant: run 2 took") || !strings.Contains(r.stderr, "(run 1,") ||
		!strings.Contains(r.stderr, ", different values)") {
		t.Errorf("stderr = %q", r.stderr)
	}
	if r := explain("other"); !strings.Contains(r.stderr, "(run 2,") || strings.Contains(r.stderr, "different values") {
		t.Errorf("stderr = %q", r.stderr)
	}

	if out := s.mustOlifant("history", "1").stdout; strings.Count(out, "  analyze  ") != 3 || strings.Count(out, "  differ  ") != 2 {
		t.Errorf("history:\n%s", out)
	}
	if out := s.mustOlifant("search", "relname").stdout; !strings.Contains(out, "pg_class") {
		t.Errorf("search:\n%s", out)
	}
	if out := s.mustOlifant("show", "1").stdout; !strings.Contains(out, "Execution Time") {
		t.Errorf("show:\n%s", out)
	}
}

func TestSeveralStatementsInOneMessage(t *testing.T) {
	s := newSession(t)
	s.mustOlifant("psql", "-c", "select 1; explain select 2; select 3")
	if r := s.onlyRun(); r.SQL != "select ?; explain select ?; select ?" || !strings.HasPrefix(r.Plan, "Result") {
		t.Errorf("got %+v", r)
	}
}

func TestErrorsAreSavedWithoutValues(t *testing.T) {
	s := newSession(t)
	s.olifant("psql", "-c", "select 'secret'::int", "-c", "select * from nowhere",
		"-c", "do $$ begin raise exception 'secret'; end $$")
	runs := s.runs()
	if len(runs) != 3 {
		t.Fatalf("got %+v", runs)
	}
	for i, want := range []struct{ code, message string }{
		{"22P02", ""}, {"42P01", `relation "nowhere" does not exist`}, {"P0001", ""},
	} {
		if runs[i].ErrorCode != want.code || runs[i].ErrorMessage != want.message {
			t.Errorf("run %d: got %q %q, want %+v", i, runs[i].ErrorCode, runs[i].ErrorMessage, want)
		}
	}
}

func TestTLSVerification(t *testing.T) {
	s := newSession(t)
	s.mustOlifant("psql", "-c", "select 1", "sslmode=verify-full sslrootcert="+server.rootCert)
	if r := s.olifant("psql", "-c", "select 1", "host=wrong.example sslmode=verify-full sslrootcert="+server.rootCert); r.code == 0 {
		t.Error("a wrong host name was accepted")
	}
	s.mustOlifant("psql", "-c", "select 1", "host=127.0.0.1 sslmode=verify-ca password='"+
		strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(password)+"' sslrootcert="+server.rootCert)
	if r := s.olifant("psql", "-c", "select 1", "sslmode=disable"); r.code == 0 || !strings.Contains(r.stderr, "no encryption") {
		t.Errorf("got %+v", r)
	}
}

func TestServiceNamesTheTarget(t *testing.T) {
	s := newSession(t)
	service := "[prod]\nhost=localhost\nhostaddr=127.0.0.1\nport=" + server.port + "\nuser=postgres\ndbname=postgres\n"
	if err := os.WriteFile(filepath.Join(s.home, ".pg_service.conf"), []byte(service), 0o600); err != nil {
		t.Fatal(err)
	}
	s.env = append(slices.DeleteFunc(s.env, func(kv string) bool { return strings.HasPrefix(kv, "PG") }), "CLAUDECODE=1")
	s.mustOlifant("psql", "--note", "a", "service=prod", "-c", "select 1")
	s.mustOlifant("psql", "--note", "a", "--target", "other", "service=prod", "-c", "select 1")
	runs := s.runs()
	if len(runs) != 2 || runs[0].Target != "prod" || runs[0].Source != sourceClaude || runs[1].Target != "other" {
		t.Errorf("got %+v", runs)
	}
}

func TestClaudeMustAddANote(t *testing.T) {
	s := newSession(t)
	s.env = append(s.env, "CLAUDECODE=1")
	for _, args := range [][]string{
		{"psql", "-c", "select 1"},
		{"psql", "--note", " ", "-c", "select 1"},
		{"psql", "-c", "select 1", "--note", "after psql's arguments"},
	} {
		if r := s.olifant(args...); r.code != 1 || !strings.Contains(r.stderr, "--note") || r.stdout != "" {
			t.Errorf("%q: %+v", args, r)
		}
	}
	if runs := s.runs(); len(runs) != 0 {
		t.Fatalf("a query without a note ran: %+v", runs)
	}

	s.mustOlifant("psql", "--version")
	s.mustOlifant("psql", "--note", "org 1234, baseline", "-c", "select 1")
	if r := s.onlyRun(); r.Note != "org 1234, baseline" || r.Source != sourceClaude {
		t.Errorf("got %+v", r)
	}
}

func TestCtrlCCancelsTheQuery(t *testing.T) {
	s := newSession(t)
	const query = "select pg_sleep(30) as only_in_ctrl_c_test"
	cmd := exec.Command(server.olifant, "psql", "-c", query)
	cmd.Env = s.env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	const running = "select count(*) from pg_stat_activity where query = '" + query + "' and state = 'active'"
	deadline := time.Now().Add(20 * time.Second)
	for s.exec(server.psql, "-XAtc", running).stdout != "1\n" {
		if time.Now().After(deadline) {
			t.Fatal("the query never started")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Error("a cancelled query succeeded")
	}
	if !strings.Contains(stderr.String(), "canceling statement due to user request") {
		t.Errorf("stderr = %q", stderr.String())
	}
	if r := s.onlyRun(); r.ErrorCode != "57014" || r.DurationMS > 25_000 {
		t.Errorf("got %+v", r)
	}
}

func TestConnectionFailureIsReported(t *testing.T) {
	s := newSession(t)
	if r := s.olifant("psql", "-c", "select 1", "port=1"); r.code != 2 || !strings.Contains(r.stderr, "olifant: localhost:1:") {
		t.Errorf("got %+v", r)
	}
	if runs := s.runs(); len(runs) != 0 {
		t.Errorf("got %+v", runs)
	}
}
