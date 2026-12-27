package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"skybridge/internal/config"
	"skybridge/internal/control"
	"skybridge/internal/supervisor"
)

var version = "0.1.0-dev"

func main() {
	cfg := config.Default()

	var (
		modeStr     = flag.String("mode", string(cfg.Mode), "traffic mode: nat, proxy, or both")
		autoStart   = flag.Bool("auto", cfg.AutoStart, "automatically start sharing whenever iPhone is plugged in")
		socketPath  = flag.String("socket", cfg.SocketPath, "Unix control socket path")
		usbIface    = flag.String("usb-if", "", "override iPhone USB interface (e.g. en7)")
		upIface     = flag.String("upstream-if", "", "override upstream Wi-Fi interface (e.g. en0)")
		minTTL      = flag.Int("min-ttl", cfg.MinTTL, "minimum ingress TTL enforced by pf scrub (65 -> exits as 64)")
		showVersion = flag.Bool("version", false, "print version and exit")
	)
	flag.Parse()

	if *showVersion {
		fmt.Printf("skybridged %s\n", version)
		return
	}

	cfg.Mode = config.Mode(*modeStr)
	cfg.AutoStart = *autoStart
	cfg.SocketPath = *socketPath
	cfg.USBInterface = *usbIface
	cfg.UpstreamInterface = *upIface
	cfg.MinTTL = *minTTL

	if err := cfg.Validate(); err != nil {
		log.Fatalf("invalid configuration: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	sup := supervisor.New(cfg, supervisor.Deps{})
	ctrl := control.NewServer(cfg.SocketPath, sup)

	errCh := make(chan error, 1)
	go func() {
		errCh <- ctrl.Start(ctx)
	}()

	go sup.Run(ctx)

	log.Printf("skybridged %s listening on %s (mode=%s, auto=%v)", version, cfg.SocketPath, cfg.Mode, cfg.AutoStart)

	select {
	case <-ctx.Done():
		log.Printf("received signal, cleaning up...")
		if err := sup.Shutdown(context.Background()); err != nil {
			log.Printf("teardown warning: %v", err)
		}
	case err := <-errCh:
		if err != nil {
			fmt.Fprintf(os.Stderr, "control server error: %v\n", err)
			_ = sup.Shutdown(context.Background())
			os.Exit(1)
		}
	}
}
