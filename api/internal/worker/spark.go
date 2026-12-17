package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// Commander spustí příkaz a vrátí jeho stdout. Přes tohle rozhraní jdou
// všechna volání sparkctl a ssh, aby šla v testech nahradit.
type Commander interface {
	Output(ctx context.Context, name string, args ...string) ([]byte, error)
}

// ExecCommander je skutečné spuštění přes os/exec. Stderr jde do chyby.
type ExecCommander struct{}

func (ExecCommander) Output(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// ---------------------------------------------------------------- broker

// Broker je půjčovna GPU (spark-broker). Worker drží lease jen tehdy,
// když má práci; prázdná fronta = žádný lease.
type Broker interface {
	// Lease čeká, až broker prostředí rozjede, a vrátí id úlohy.
	Lease(ctx context.Context) (string, error)
	Heartbeat(ctx context.Context, id string) error
	Done(ctx context.Context, id string, metrics any) error
	Fail(ctx context.Context, id, msg string) error
}

// Sparkctl volá CLI brokeru.
type Sparkctl struct {
	Bin      string
	Project  string
	Services string
	Minutes  int
	Priority int
	Title    string
	Cmd      Commander
}

func (s *Sparkctl) Lease(ctx context.Context) (string, error) {
	out, err := s.Cmd.Output(ctx, s.Bin, "lease", s.Project, s.Services,
		strconv.Itoa(s.Minutes), strconv.Itoa(s.Priority), s.Title)
	if err != nil {
		return "", fmt.Errorf("sparkctl lease: %w", err)
	}
	// Id je poslední neprázdný řádek stdoutu.
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	id := strings.TrimSpace(lines[len(lines)-1])
	if id == "" || strings.ContainsAny(id, " \t") {
		return "", fmt.Errorf("sparkctl lease nevrátil id úlohy: %q", out)
	}
	return id, nil
}

func (s *Sparkctl) Heartbeat(ctx context.Context, id string) error {
	if _, err := s.Cmd.Output(ctx, s.Bin, "hb", id); err != nil {
		return fmt.Errorf("sparkctl hb: %w", err)
	}
	return nil
}

func (s *Sparkctl) Done(ctx context.Context, id string, metrics any) error {
	b, err := json.Marshal(metrics)
	if err != nil {
		return err
	}
	if _, err := s.Cmd.Output(ctx, s.Bin, "done", id, string(b)); err != nil {
		return fmt.Errorf("sparkctl done: %w", err)
	}
	return nil
}

func (s *Sparkctl) Fail(ctx context.Context, id, msg string) error {
	if _, err := s.Cmd.Output(ctx, s.Bin, "fail", id, msg); err != nil {
		return fmt.Errorf("sparkctl fail: %w", err)
	}
	return nil
}

// NoBroker je režim local: GPU se nepůjčuje, ComfyUI už běží.
type NoBroker struct{}

func (NoBroker) Lease(context.Context) (string, error)      { return "local", nil }
func (NoBroker) Heartbeat(context.Context, string) error    { return nil }
func (NoBroker) Done(context.Context, string, any) error    { return nil }
func (NoBroker) Fail(context.Context, string, string) error { return nil }

// ---------------------------------------------------------------- tunel

// Tunnel zpřístupní ComfyUI na GPU stroji lokálně.
type Tunnel interface {
	Open() (Closer, error)
}

// Closer zavře otevřený tunel.
type Closer interface{ Close() error }

// Spawner spustí dlouho běžící proces (ssh -N) a vrátí ho k ukončení.
type Spawner func(name string, args ...string) (Closer, error)

// SSHTunnel je `ssh -N -L`. Proces patří workeru a končí s lease.
type SSHTunnel struct {
	Host       string
	LocalPort  int
	RemotePort int
	Spawn      Spawner
	// CheckPort ověří, že lokální port je volný. Obsazený port znamená
	// cizí tunel nebo službu a worker by mluvil se špatným strojem.
	// Nil = bez kontroly (testy).
	CheckPort func(port int) error
}

func (t *SSHTunnel) Args() []string {
	return []string{"-N",
		"-o", "ExitOnForwardFailure=yes",
		"-o", "ServerAliveInterval=30",
		"-o", "BatchMode=yes",
		"-L", fmt.Sprintf("127.0.0.1:%d:127.0.0.1:%d", t.LocalPort, t.RemotePort),
		t.Host}
}

func (t *SSHTunnel) Open() (Closer, error) {
	if t.CheckPort != nil {
		if err := t.CheckPort(t.LocalPort); err != nil {
			return nil, fmt.Errorf("lokální port %d pro tunel na %s je obsazený (cizí tunel?), nastav jiný: %w", t.LocalPort, t.Host, err)
		}
	}
	c, err := t.Spawn("ssh", t.Args()...)
	if err != nil {
		return nil, fmt.Errorf("ssh tunel na %s: %w", t.Host, err)
	}
	return c, nil
}

// Tunnels otevře víc tunelů najednou (ComfyUI a vision model). Když
// některý selže, už otevřené zavře.
type Tunnels []Tunnel

func (ts Tunnels) Open() (Closer, error) {
	var opened multiCloser
	for _, t := range ts {
		c, err := t.Open()
		if err != nil {
			_ = opened.Close()
			return nil, err
		}
		opened = append(opened, c)
	}
	return opened, nil
}

type multiCloser []Closer

func (m multiCloser) Close() error {
	var first error
	for i := len(m) - 1; i >= 0; i-- {
		if err := m[i].Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// NoTunnel je pro režim local: ComfyUI je dostupné přímo.
type NoTunnel struct{}

func (NoTunnel) Open() (Closer, error) { return nopCloser{}, nil }

type nopCloser struct{}

func (nopCloser) Close() error { return nil }

// ExecSpawn spouští proces přes os/exec. Close ho zabije a počká na něj.
func ExecSpawn(name string, args ...string) (Closer, error) {
	cmd := exec.Command(name, args...)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return procCloser{cmd}, nil
}

type procCloser struct{ cmd *exec.Cmd }

func (p procCloser) Close() error {
	_ = p.cmd.Process.Kill()
	_ = p.cmd.Wait() // po Kill vrací "signal: killed", to je očekávané
	return nil
}

// ---------------------------------------------------------------- vzdálené soubory

// RemoteFS maže soubory na GPU stroji (LoRA, pracovní fotky, vstupy
// a výstupy ComfyUI). Cesty smí obsahovat glob.
type RemoteFS interface {
	Remove(ctx context.Context, paths ...string) error
}

// SSHFS maže přes `ssh host rm -rf --`. Glob rozbalí vzdálený shell;
// cesty skládá worker z ověřených UUID, nic od uživatele.
type SSHFS struct {
	Host string
	Cmd  Commander
}

func (s *SSHFS) Remove(ctx context.Context, paths ...string) error {
	if len(paths) == 0 {
		return nil
	}
	args := append([]string{"-o", "BatchMode=yes", s.Host, "rm", "-rf", "--"}, paths...)
	if _, err := s.Cmd.Output(ctx, "ssh", args...); err != nil {
		return fmt.Errorf("mazání na %s: %w", s.Host, err)
	}
	return nil
}

// LocalFS maže lokálně (worker běží přímo na GPU stroji).
type LocalFS struct{}

func (LocalFS) Remove(_ context.Context, paths ...string) error {
	for _, p := range paths {
		matches, err := filepath.Glob(p)
		if err != nil {
			return fmt.Errorf("glob %s: %w", p, err)
		}
		for _, m := range matches {
			if err := os.RemoveAll(m); err != nil {
				return fmt.Errorf("mazání %s: %w", m, err)
			}
		}
	}
	return nil
}

// LocalPortFree ověří, že na 127.0.0.1 a ::1 nikdo neposlouchá.
func LocalPortFree(port int) error {
	for _, addr := range []string{fmt.Sprintf("127.0.0.1:%d", port), fmt.Sprintf("[::1]:%d", port)} {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			if strings.Contains(addr, "::1") && strings.Contains(err.Error(), "cannot assign") {
				continue // stroj bez IPv6 loopbacku
			}
			return err
		}
		_ = l.Close()
	}
	return nil
}
