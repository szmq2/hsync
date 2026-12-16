// hsync is the PC client for hsync.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"hsync/client-pc/internal/autostart"
	"hsync/client-pc/internal/config"
	"hsync/client-pc/internal/desktop"
	"hsync/client-pc/internal/state"
	"hsync/client-pc/internal/syncer"
	"hsync/client-pc/internal/tray"
)

const version = "0.1.0-m2"

func main() {
	log.SetFlags(log.LstdFlags)
	if len(os.Args) < 2 {
		runGUI(nil)
		return
	}
	switch os.Args[1] {
	case "sync":
		attachParentConsole()
		runSync(os.Args[2:])
	case "status":
		attachParentConsole()
		runStatus(os.Args[2:])
	case "autostart":
		attachParentConsole()
		runAutostart(os.Args[2:])
	case "gui":
		runGUI(os.Args[2:])
	case "version", "--version", "-version":
		attachParentConsole()
		fmt.Println(version)
	default:
		if strings.HasPrefix(os.Args[1], "-") {
			runGUI(os.Args[1:])
			return
		}
		attachParentConsole()
		usage()
		os.Exit(2)
	}
}

func runGUI(args []string) {
	fs := flag.NewFlagSet("gui", flag.ContinueOnError)
	cfgPath := configPath(fs)
	minimized := fs.Bool("minimized", false, "start hidden in the notification area")
	if err := fs.Parse(args); err != nil {
		return
	}
	if err := desktop.Run(desktop.Options{
		Version:     version,
		ConfigPath:  *cfgPath,
		StartHidden: *minimized,
	}); err != nil {
		log.Printf("desktop: %v", err)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage: hsync [command] [flags]

commands:
  (none)     open the desktop window
  gui        open the desktop window
  sync       start the sync daemon
  status     show local sync state
  autostart  manage Windows login startup (enable|disable|status)
  version    print the client version`)
}

func configPath(fs *flag.FlagSet) *string {
	return fs.String("config", "", "path to config.toml (default: user config dir)")
}

func runSync(args []string) {
	fs := flag.NewFlagSet("sync", flag.ExitOnError)
	cfgPath := configPath(fs)
	withTray := fs.Bool("tray", false, "run with a Windows tray icon")
	once := fs.Bool("once", false, "run one sync pass and exit")
	_ = fs.Parse(args)

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	eng, err := syncer.New(ctx, cfg, log.Default())
	if err != nil {
		log.Fatalf("init: %v", err)
	}
	if *once {
		eng.RunOnce(ctx)
		return
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-stop
		cancel()
	}()

	if *withTray {
		go eng.Run(ctx)
		if err := tray.Run(ctx, cancel, eng, cfg.Path); err != nil {
			log.Printf("tray: %v", err)
			<-ctx.Done()
		}
		return
	}
	eng.Run(ctx)
}

func runStatus(args []string) {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	cfgPath := configPath(fs)
	_ = fs.Parse(args)
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	st, err := state.Open(cfg.Client.StateDir)
	if err != nil {
		log.Fatalf("state: %v", err)
	}
	fmt.Printf("config: %s\nstate:  %s\ndevice: %s\n", cfg.Path, cfg.Client.StateDir, cfg.Device.Name)
	for _, sc := range cfg.SyncSets {
		s, err := st.Load(sc.ID)
		if err != nil {
			fmt.Printf("%s: error: %v\n", sc.ID, err)
			continue
		}
		live, deleted := 0, 0
		for _, e := range s.Entries {
			if e.Deleted {
				deleted++
			} else {
				live++
			}
		}
		fmt.Printf("%s: root=%s cursor=%d entries=%d tombstones=%d pending_uploads=%d initialized=%v\n",
			sc.ID, sc.LocalRoot, s.Cursor, live, deleted, len(s.Uploads), s.Initialized)
	}
}

func runAutostart(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: hsync autostart <enable|disable|status> --config <path>")
		os.Exit(2)
	}
	sub := args[0]
	fs := flag.NewFlagSet("autostart "+sub, flag.ExitOnError)
	cfgPath := configPath(fs)
	_ = fs.Parse(args[1:])
	switch sub {
	case "enable":
		path := resolveConfig(*cfgPath)
		if err := autostart.Enable(path); err != nil {
			log.Fatalf("enable autostart: %v", err)
		}
		cmd, _ := autostart.Command(path)
		fmt.Printf("autostart enabled: %s\n", cmd)
	case "disable":
		if err := autostart.Disable(); err != nil {
			log.Fatalf("disable autostart: %v", err)
		}
		fmt.Println("autostart disabled")
	case "status":
		cmd, ok, err := autostart.Status()
		if err != nil {
			log.Fatalf("autostart status: %v", err)
		}
		if !ok {
			fmt.Println("autostart: disabled")
			return
		}
		fmt.Printf("autostart: enabled\n%s\n", cmd)
	default:
		fmt.Fprintf(os.Stderr, "unknown autostart command %q\n", sub)
		os.Exit(2)
	}
}

func resolveConfig(path string) string {
	if path == "" {
		def, err := config.DefaultPath()
		if err == nil {
			path = def
		}
	}
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}
