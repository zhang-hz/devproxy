package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"devproxy/internal/config"
	"devproxy/internal/fileproxy"
	"devproxy/internal/ghcdn"
	"devproxy/internal/ghcr"
	"devproxy/internal/httpx"
	"devproxy/internal/limiter"
	"devproxy/internal/netguard"
	"devproxy/internal/registryproxy"
	"devproxy/internal/rules"
)

var version = "dev"

const shutdownGrace = 10 * time.Second

func main() {
	os.Exit(dispatch(os.Args[1:]))
}

func dispatch(args []string) int {
	if len(args) == 0 {
		usage()
		return 2
	}
	switch args[0] {
	case "run":
		return runCmd(args[1:])
	case "check":
		return checkCmd(args[1:])
	case "token":
		return tokenCmd(args[1:])
	case "version":
		fmt.Printf("devproxy %s %s %s/%s\n", version, runtime.Version(), runtime.GOOS, runtime.GOARCH)
		return 0
	default:
		usage()
		return 2
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `usage:
  devproxy run   -config /etc/devproxy/config.toml
  devproxy check -config /etc/devproxy/config.toml
  devproxy token [-name NAME]
  devproxy version
`)
}

func runCmd(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	configPath := fs.String("config", "", "path to TOML config")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return 2
	}
	if *configPath == "" {
		usage()
		return 2
	}

	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(log)
	loaded, err := config.Load(*configPath)
	if err != nil {
		log.Error("config error", "error", err)
		return 2
	}
	logWarnings(log, loaded.Warnings)
	snap := loaded.Snapshot

	provider := &snapshotProvider{}
	provider.Set(snap)
	lim := limiter.New(snap.QuotaLocation)
	blockedGHCR, err := rules.CompileHost("ghcr.io")
	if err != nil {
		log.Error("internal configuration error", "error", err)
		return 2
	}

	fileClient := &dynamicDoer{}
	registryClient := &dynamicDoer{}
	if err := setClients(snap, provider, fileClient, registryClient, blockedGHCR); err != nil {
		log.Error("client setup failed", "error", err)
		return 2
	}

	broker := ghcr.NewBroker(registryClient, userAgent(), 512)
	metadataClient := netguard.New(netguard.Options{
		AllowedSchemes: map[string]bool{"https": true},
		AllowedPorts:   map[int]bool{443: true},
		MaxRedirects:   5,
		RedirectAllowed: func(from, to *url.URL) bool {
			return strings.EqualFold(from.Hostname(), to.Hostname())
		},
	})
	ghResolver := ghcdn.NewResolver(metadataClient, userAgent())
	ipLimiter := httpx.NewIPLimiter(100, 200, 10*time.Minute)
	clientIP := httpx.TrustedClientIP(func() []netip.Prefix {
		if cur := provider.Snapshot(); cur != nil {
			return cur.TrustedProxies
		}
		return nil
	})
	fileDeny := func(w http.ResponseWriter, _ *http.Request) {
		httpx.WriteFileError(w, httpx.RequestID(), http.StatusTooManyRequests, "request rate limit exceeded")
	}
	registryDeny := func(w http.ResponseWriter, _ *http.Request) {
		httpx.WriteRegistryError(w, httpx.RequestID(), http.StatusTooManyRequests, "TOOMANYREQUESTS", "request rate limit exceeded")
	}
	fileHandler := ipLimiter.Wrap(fileproxy.New(provider, lim, fileClient, ghResolver, log, version), fileDeny, clientIP)
	registryHandler := ipLimiter.Wrap(registryproxy.New(provider, lim, broker, registryClient, log, version), registryDeny, clientIP)

	fileLn, err := net.Listen("tcp", snap.FileListen)
	if err != nil {
		log.Error("file listener failed", "listen", snap.FileListen, "error", err)
		return 2
	}
	registryLn, err := net.Listen("tcp", snap.RegistryListen)
	if err != nil {
		_ = fileLn.Close()
		log.Error("registry listener failed", "listen", snap.RegistryListen, "error", err)
		return 2
	}

	fileSrv := newServer(fileHandler)
	registrySrv := newServer(registryHandler)
	serveErr := make(chan error, 2)
	go func() {
		if err := fileSrv.Serve(fileLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- fmt.Errorf("file server: %w", err)
		}
	}()
	go func() {
		if err := registrySrv.Serve(registryLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- fmt.Errorf("registry server: %w", err)
		}
	}()

	log.Info("startup",
		"version", version,
		"file_listen", snap.FileListen,
		"registry_listen", snap.RegistryListen,
		"registry_origin", snap.RegistryPublicURL,
		"open", snap.Open,
		"tokens", snap.TokenCount(),
		"rules", snap.RuleCount(),
	)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)

	for {
		select {
		case <-ctx.Done():
			log.Info("shutdown", "reason", "signal")
			shutdown(log, fileSrv, registrySrv)
			return 0
		case err := <-serveErr:
			log.Error("server error", "error", err)
			shutdown(log, fileSrv, registrySrv)
			return 1
		case <-hup:
			reload(log, *configPath, snap, provider, lim, fileClient, registryClient, blockedGHCR)
		}
	}
}

func newServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
}

func shutdown(log *slog.Logger, servers ...*http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	for _, srv := range servers {
		if err := srv.Shutdown(ctx); err != nil {
			log.Error("graceful shutdown failed", "error", err)
			_ = srv.Close()
		}
	}
}

func reload(log *slog.Logger, path string, old *config.Snapshot, provider *snapshotProvider, lim *limiter.Limiter, fileClient, registryClient *dynamicDoer, blocked rules.HostPattern) {
	loaded, err := config.Load(path)
	if err != nil {
		log.Error("config reload failed; keeping previous config", "error", err)
		return
	}
	newSnap := loaded.Snapshot
	if newSnap.FileListen != old.FileListen || newSnap.RegistryListen != old.RegistryListen {
		log.Warn("listener changes require restart; keeping existing listeners",
			"old_file", old.FileListen, "new_file", newSnap.FileListen,
			"old_registry", old.RegistryListen, "new_registry", newSnap.RegistryListen)
		newSnap.FileListen = old.FileListen
		newSnap.RegistryListen = old.RegistryListen
	}
	if err := setClients(newSnap, provider, fileClient, registryClient, blocked); err != nil {
		log.Error("config reload client setup failed; keeping previous config", "error", err)
		return
	}
	provider.Set(newSnap)
	lim.SetLocation(newSnap.QuotaLocation)
	logWarnings(log, loaded.Warnings)
	log.Info("config reloaded",
		"file_listen", newSnap.FileListen,
		"registry_listen", newSnap.RegistryListen,
		"registry_origin", newSnap.RegistryPublicURL,
		"open", newSnap.Open,
		"tokens", newSnap.TokenCount(),
		"rules", newSnap.RuleCount(),
	)
}

func logWarnings(log *slog.Logger, warnings []string) {
	for _, w := range warnings {
		log.Warn("config warning", "warning", w)
	}
}

func checkCmd(args []string) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	configPath := fs.String("config", "", "path to TOML config")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return 2
	}
	if *configPath == "" {
		usage()
		return 2
	}
	loaded, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "config error: %v\n", err)
		return 2
	}
	fmt.Printf("config OK: %s\n", loaded.Snapshot.Summary())
	for _, w := range loaded.SortedWarnings() {
		fmt.Fprintf(os.Stderr, "warning: %s\n", w)
	}
	return 0
}

func tokenCmd(args []string) int {
	fs := flag.NewFlagSet("token", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	name := fs.String("name", "REPLACE_ME", "token name")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return 2
	}
	if !regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`).MatchString(*name) {
		fmt.Fprintln(os.Stderr, "invalid token name")
		return 2
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		fmt.Fprintf(os.Stderr, "random source failed: %v\n", err)
		return 1
	}
	secret := "dp-" + hex.EncodeToString(b[:])
	fmt.Printf("[[tokens]]\nname = %q\nsecret = %q\nenabled = true\n", *name, secret)
	return 0
}

func userAgent() string { return "devproxy/" + version }

func setClients(snap *config.Snapshot, provider *snapshotProvider, fileDyn, registryDyn *dynamicDoer, blockedGHCR rules.HostPattern) error {
	fileRedirect := func(from, to *url.URL) bool {
		cur := provider.Snapshot()
		if cur == nil {
			return false
		}
		if !rules.RedirectAllowed(from.Hostname(), to.Hostname(), cur.RedirectHosts, cur.Open, []rules.HostPattern{blockedGHCR}) {
			return false
		}
		return cur.RedirectPathAllowed(to.Hostname(), to.Path)
	}
	fileClient := netguard.New(netguard.Options{
		AllowedSchemes:  snap.AllowedSchemes,
		AllowedPorts:    snap.AllowedPorts,
		MaxRedirects:    snap.MaxRedirects,
		RedirectAllowed: fileRedirect,
	})
	registryRedirect := func(from, to *url.URL) bool {
		cur := provider.Snapshot()
		if cur == nil {
			return false
		}
		if !rules.RedirectAllowed(from.Hostname(), to.Hostname(), cur.RedirectHosts, cur.Open, nil) {
			return false
		}
		return cur.RedirectPathAllowed(to.Hostname(), to.Path)
	}
	registryClient := netguard.New(netguard.Options{
		AllowedSchemes:  map[string]bool{"https": true},
		AllowedPorts:    map[int]bool{443: true},
		MaxRedirects:    snap.MaxRedirects,
		RedirectAllowed: registryRedirect,
	})
	fileDyn.Set(fileClient)
	registryDyn.Set(registryClient)
	return nil
}

type snapshotProvider struct {
	v atomic.Pointer[config.Snapshot]
}

func (p *snapshotProvider) Snapshot() *config.Snapshot { return p.v.Load() }
func (p *snapshotProvider) Set(s *config.Snapshot)     { p.v.Store(s) }

type clientBox struct {
	doer httpx.Doer
}

type dynamicDoer struct {
	v atomic.Pointer[clientBox]
}

func (d *dynamicDoer) Set(c httpx.Doer) {
	d.v.Store(&clientBox{doer: c})
}

func (d *dynamicDoer) Do(r *http.Request) (*http.Response, error) {
	box := d.v.Load()
	if box == nil || box.doer == nil {
		return nil, errors.New("http client is not ready")
	}
	return box.doer.Do(r)
}
