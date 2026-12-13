package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"github.com/sammwyy/startship/internal/agent"
	"github.com/sammwyy/startship/internal/version"
)

func main() {
	dir := flag.String("data", "/var/lib/startship-agent", "private agent state directory")
	enroll := flag.String("enroll", "", "path to a private enrollment JSON file (enroll and exit)")
	join := flag.String("join", "", "controller HTTPS URL (read invitation securely from stdin)")
	joinCA := flag.String("join-ca", "", "verified controller CA path")
	joinPeer := flag.String("join-tailnet-peer", "", "fixed Tailscale controller IP")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version.Version)
		return
	}
	if runtime.GOOS != "linux" {
		log.Fatal("startship-agent requires Linux")
	}
	if flag.NArg() != 0 {
		log.Fatal("unexpected positional arguments")
	}
	if err := os.MkdirAll(*dir, 0700); err != nil {
		log.Fatal(err)
	}
	if info, err := os.Lstat(*dir); err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		log.Fatal("agent state directory must be a private directory")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	var err error
	if *join != "" {
		if *enroll != "" || *joinCA == "" {
			log.Fatal("join needs a verified CA and cannot be combined with enroll")
		}
		err = agent.Join(ctx, *dir, *join, *joinCA, *joinPeer, os.Stdin)
	} else if *enroll != "" {
		err = agent.Enroll(ctx, *dir, *enroll)
	} else {
		err = agent.Run(ctx, *dir)
	}
	if err != nil {
		log.Fatal(err)
	}
}
