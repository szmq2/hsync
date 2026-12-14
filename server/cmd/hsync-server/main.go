// hs implements the hsync server: device auth, sync-set APIs,
// chunked upload/download, change log, trash, delete confirmation and WebSocket
// notifications.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"hsync/server/internal/admin"
	"hsync/server/internal/api"
	"hsync/server/internal/store"
)

const version = "0.1.0-m1"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "serve":
		runServe(os.Args[2:])
	case "device":
		runDevice(os.Args[2:])
	case "sync-set":
		runSyncSet(os.Args[2:])
	case "admin":
		runAdmin(os.Args[2:])
	case "version", "--version", "-version":
		fmt.Println(version)
	case "help", "--help", "-h":
		fmt.Fprint(os.Stdout, usageText)
	default:
		usage()
		os.Exit(2)
	}
}

const usageText = `usage: hs <command> [flags]

commands:
  serve        start the HTTP/WebSocket server
  device       manage devices (add, list, revoke, delete)
  sync-set     manage sync sets (add, list, grant, revoke)
  admin        manage the web console (set-password)
  version      print the server version
`

func usage() {
	fmt.Fprint(os.Stderr, usageText)
}

// validateListen rejects plaintext listeners on non-loopback addresses.
func validateListen(addr, cert, key string) error {
	if (cert == "") != (key == "") {
		return errors.New("--tls-cert and --tls-key must be set together")
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid -addr %q: %w", addr, err)
	}
	if cert != "" {
		return nil
	}
	if !isLoopbackListenHost(host) {
		return fmt.Errorf("refusing to listen on non-loopback address %q without TLS; set --tls-cert and --tls-key", addr)
	}
	return nil
}

func isLoopbackListenHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func runServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	addr := fs.String("addr", "127.0.0.1:8443", "listen address (non-loopback requires TLS)")
	tlsCert := fs.String("tls-cert", "", "TLS certificate file (PEM)")
	tlsKey := fs.String("tls-key", "", "TLS private key file (PEM)")
	certAlias := fs.String("cert", "", "deprecated alias for -tls-cert")
	keyAlias := fs.String("key", "", "deprecated alias for -tls-key")
	dataDir := fs.String("data", "./data", "data directory")
	trashDays := fs.Int("trash-retention-days", 30, "trash retention in days (0 = no expiry)")
	trashMax := fs.Int64("trash-max-bytes", 50<<30, "trash size cap in bytes (0 = unlimited)")
	uploadExpiryHours := fs.Int("upload-expiry-hours", 24, "upload session lifetime in hours")
	_ = fs.Parse(args)

	certFile, keyFile := *tlsCert, *tlsKey
	if certFile == "" {
		certFile = *certAlias
	}
	if keyFile == "" {
		keyFile = *keyAlias
	}
	if err := validateListen(*addr, certFile, keyFile); err != nil {
		log.Fatal(err)
	}
	st, err := store.Open(*dataDir, store.Options{
		Trash:        store.TrashConfig{RetentionDays: *trashDays, MaxBytes: *trashMax},
		UploadExpiry: time.Duration(*uploadExpiryHours) * time.Hour,
	})
	if err != nil {
		log.Fatalf("open store: %v", err)
	}
	defer st.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_ = st.CleanTrash(ctx)
		_ = st.CleanupUploads(ctx)
	}()
	go maintenanceLoop(ctx, "trash cleanup", time.Hour, st.CleanTrash)
	go maintenanceLoop(ctx, "upload cleanup", 15*time.Minute, st.CleanupUploads)

	hub := api.NewHub(st)
	apiRouter := api.NewRouter(st, hub, api.Options{
		Version:          version,
		DefaultChunkSize: store.DefaultChunkSize,
		MaxChunkSize:     store.MaxChunkSize,
		MaxBatchItems:    1000,
		MaxPathBytes:     1024,
	})
	adminHandler := admin.NewHandler(st, admin.Options{Version: version, Notify: hub.Notify})
	root := http.NewServeMux()
	root.Handle("/admin", adminHandler)
	root.Handle("/admin/", adminHandler)
	root.Handle("/", apiRouter)

	srv := &http.Server{
		Addr:              *addr,
		Handler:           root,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		log.Printf("hs %s listening on %s (data: %s)", version, *addr, st.DataDir())
		if certFile != "" {
			log.Print("TLS enabled")
			errCh <- srv.ListenAndServeTLS(certFile, keyFile)
			return
		}
		log.Print("TLS disabled: loopback listener only")
		errCh <- srv.ListenAndServe()
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	select {
	case err := <-errCh:
		if err != nil && err != http.ErrServerClosed {
			log.Fatalf("serve: %v", err)
		}
	case sig := <-stop:
		log.Printf("received %s, shutting down", sig)
		cancel()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutdownCancel()
		_ = srv.Shutdown(shutdownCtx)
	}
}

func maintenanceLoop(ctx context.Context, name string, interval time.Duration, fn func(context.Context) error) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := fn(ctx); err != nil {
				log.Printf("%s failed: %v", name, err)
			}
		}
	}
}

func adminStore(dataDir string) *store.Store {
	st, err := store.Open(dataDir, store.Options{
		Trash:        store.TrashConfig{RetentionDays: 30, MaxBytes: 50 << 30},
		UploadExpiry: 24 * time.Hour,
	})
	if err != nil {
		log.Fatalf("open store: %v", err)
	}
	return st
}

func runDevice(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: hs device <add|list|revoke|delete> [flags]")
		os.Exit(2)
	}
	switch args[0] {
	case "add":
		fs := flag.NewFlagSet("device add", flag.ExitOnError)
		dataDir := fs.String("data", "./data", "data directory")
		name := fs.String("name", "", "device name")
		_ = fs.Parse(args[1:])
		if *name == "" {
			log.Fatal("--name is required")
		}
		st := adminStore(*dataDir)
		defer st.Close()
		d, token, err := st.CreateDevice(context.Background(), *name)
		if err != nil {
			log.Fatalf("create device: %v", err)
		}
		fmt.Printf("device_id: %s\nname: %s\nenrollment_token: %s\n", d.ID, d.Name, token)
		fmt.Println("Fill the enrollment token into the client wizard; the client generates its own key pair.")
	case "list":
		fs := flag.NewFlagSet("device list", flag.ExitOnError)
		dataDir := fs.String("data", "./data", "data directory")
		_ = fs.Parse(args[1:])
		st := adminStore(*dataDir)
		defer st.Close()
		devices, err := st.ListDevices(context.Background())
		if err != nil {
			log.Fatalf("list devices: %v", err)
		}
		for _, d := range devices {
			state := "active"
			if d.RevokedAt != nil {
				state = "revoked"
			}
			enrolled := "no"
			if d.PublicKey != nil {
				enrolled = "yes"
			}
			fmt.Printf("%s\t%s\t%s\tenrolled=%s\n", d.ID, d.Name, state, enrolled)
		}
	case "revoke":
		fs := flag.NewFlagSet("device revoke", flag.ExitOnError)
		dataDir := fs.String("data", "./data", "data directory")
		name := fs.String("name", "", "device name")
		_ = fs.Parse(args[1:])
		if *name == "" {
			log.Fatal("--name is required")
		}
		st := adminStore(*dataDir)
		defer st.Close()
		if err := st.RevokeDevice(context.Background(), *name); err != nil {
			log.Fatalf("revoke device: %v", err)
		}
		fmt.Printf("revoked %s\n", *name)
	case "delete":
		fs := flag.NewFlagSet("device delete", flag.ExitOnError)
		dataDir := fs.String("data", "./data", "data directory")
		name := fs.String("name", "", "device name")
		_ = fs.Parse(args[1:])
		if *name == "" {
			log.Fatal("--name is required")
		}
		st := adminStore(*dataDir)
		defer st.Close()
		if err := st.DeleteDevice(context.Background(), *name); err != nil {
			log.Fatalf("delete device: %v", err)
		}
		fmt.Printf("deleted %s\n", *name)
	default:
		fmt.Fprintln(os.Stderr, "unknown device command")
		os.Exit(2)
	}
}

// stringList collects repeatable flag values and also accepts comma-separated
// input, e.g. --sync-set docs --sync-set photos or --sync-set docs,photos.
type stringList []string

func (v *stringList) String() string { return strings.Join(*v, ",") }

func (v *stringList) Set(raw string) error {
	for _, part := range strings.Split(raw, ",") {
		if p := strings.TrimSpace(part); p != "" {
			*v = append(*v, p)
		}
	}
	return nil
}

func runAdmin(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: hs admin set-password [flags]")
		os.Exit(2)
	}
	switch args[0] {
	case "set-password":
		fs := flag.NewFlagSet("admin set-password", flag.ExitOnError)
		dataDir := fs.String("data", "./data", "data directory")
		password := fs.String("password", "", "administrator password (omit to read from stdin)")
		_ = fs.Parse(args[1:])
		pw := *password
		if pw == "" {
			input, err := io.ReadAll(os.Stdin)
			if err != nil {
				log.Fatalf("read password from stdin: %v", err)
			}
			pw = strings.TrimRight(string(input), "\r\n")
		}
		if len(pw) < 8 {
			log.Fatal("password must be at least 8 characters")
		}
		hash, err := admin.HashPassword(pw)
		if err != nil {
			log.Fatalf("hash password: %v", err)
		}
		st := adminStore(*dataDir)
		defer st.Close()
		if err := st.SetAdminPassword(context.Background(), hash); err != nil {
			log.Fatalf("set admin password: %v", err)
		}
		fmt.Println("admin password updated; open /admin to log in")
	default:
		fmt.Fprintln(os.Stderr, "unknown admin command")
		os.Exit(2)
	}
}

func runSyncSet(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: hs sync-set <add|list|grant|revoke> [flags]")
		os.Exit(2)
	}
	switch args[0] {
	case "add":
		fs := flag.NewFlagSet("sync-set add", flag.ExitOnError)
		dataDir := fs.String("data", "./data", "data directory")
		id := fs.String("id", "", "sync set id")
		name := fs.String("name", "", "display name")
		root := fs.String("root", "", "root path under data/files; empty means the whole data/files tree and is only allowed when no other sync sets exist")
		mode := fs.String("mode", store.ModeBidirectional, "bidirectional | read_only | upload_only")
		threshold := fs.Int("delete-threshold", 20, "bulk delete confirmation threshold")
		_ = fs.Parse(args[1:])
		if *id == "" {
			log.Fatal("--id is required")
		}
		if *name == "" {
			log.Fatal("--name is required")
		}
		st := adminStore(*dataDir)
		defer st.Close()
		ss, err := st.CreateSyncSet(context.Background(), *id, *name, *root, *mode, *threshold)
		if err != nil {
			log.Fatalf("create sync set: %v", err)
		}
		fmt.Printf("created sync set %s (root=%s, mode=%s)\n", ss.ID, ss.RootPath, ss.Mode)
	case "list":
		fs := flag.NewFlagSet("sync-set list", flag.ExitOnError)
		dataDir := fs.String("data", "./data", "data directory")
		_ = fs.Parse(args[1:])
		st := adminStore(*dataDir)
		defer st.Close()
		sets, err := st.ListAllSyncSets(context.Background())
		if err != nil {
			log.Fatalf("list sync sets: %v", err)
		}
		for _, ss := range sets {
			fmt.Printf("%s\t%s\troot=%s\tmode=%s\tthreshold=%d\n", ss.ID, ss.Name, ss.RootPath, ss.Mode, ss.DeleteConfirmThreshold)
		}
	case "grant":
		fs := flag.NewFlagSet("sync-set grant", flag.ExitOnError)
		dataDir := fs.String("data", "./data", "data directory")
		var syncSetIDs stringList
		fs.Var(&syncSetIDs, "sync-set", "sync set id (repeatable or comma-separated)")
		deviceName := fs.String("device", "", "device name")
		localHint := fs.String("local-hint", "", "client local path hint")
		_ = fs.Parse(args[1:])
		if len(syncSetIDs) == 0 || *deviceName == "" {
			log.Fatal("at least one --sync-set and --device are required")
		}
		st := adminStore(*dataDir)
		defer st.Close()
		d, err := st.GetDeviceByName(context.Background(), *deviceName)
		if err != nil {
			log.Fatalf("device: %v", err)
		}
		seen := map[string]bool{}
		for _, syncSetID := range syncSetIDs {
			if seen[syncSetID] {
				continue
			}
			seen[syncSetID] = true
			if err := st.GrantSyncSet(context.Background(), syncSetID, d.ID, *localHint); err != nil {
				log.Fatalf("grant %s: %v", syncSetID, err)
			}
			fmt.Printf("granted %s to %s\n", syncSetID, *deviceName)
		}
	case "revoke":
		fs := flag.NewFlagSet("sync-set revoke", flag.ExitOnError)
		dataDir := fs.String("data", "./data", "data directory")
		syncSetID := fs.String("sync-set", "", "sync set id")
		deviceName := fs.String("device", "", "device name")
		_ = fs.Parse(args[1:])
		if *syncSetID == "" || *deviceName == "" {
			log.Fatal("--sync-set and --device are required")
		}
		st := adminStore(*dataDir)
		defer st.Close()
		d, err := st.GetDeviceByName(context.Background(), *deviceName)
		if err != nil {
			log.Fatalf("device: %v", err)
		}
		if err := st.RevokeSyncSet(context.Background(), *syncSetID, d.ID); err != nil {
			log.Fatalf("revoke: %v", err)
		}
		fmt.Printf("revoked %s from %s\n", *syncSetID, *deviceName)
	default:
		fmt.Fprintln(os.Stderr, "unknown sync-set command")
		os.Exit(2)
	}
}
