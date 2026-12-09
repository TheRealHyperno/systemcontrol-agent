package main

import (
	"context"
	"fmt"
	"time"

	"github.com/TheRealHyperno/systemc/internal/frontend"
	"github.com/TheRealHyperno/systemc/internal/web"
)

// runDaemon starts every enabled frontend plus the web panel and blocks
// until the context is cancelled. One frontend crashing never takes the
// others down: the daemon returns per-startup errors instead of aborting.
func runDaemon(ctx context.Context, rt *appRuntime) error {
	fmt.Printf("%s on %s (%s)\n", rt.cfg.Identity.Name, rt.cfg.EffectiveModel(), rt.cfgSource())

	// Approval prompters: chat surfaces register; the web panel resolves
	// through its API, so it needs no prompter.
	router := frontend.NewRouter(rt.agent, rt.bus)

	if rt.cfg.Discord.Enabled {
		d := frontend.NewDiscord(rt.cfg.Discord, rt.bus, router)
		rt.apprs.AddPrompter(d.NewPrompter())
		if err := d.Start(ctx); err != nil {
			fmt.Println("⚠ discord failed to start:", err)
		}
	}
	if rt.cfg.Stoat.Enabled {
		s := frontend.NewStoat(rt.cfg.Stoat, rt.bus, router)
		rt.apprs.AddPrompter(s.NewPrompter())
		if err := s.Start(ctx); err != nil {
			fmt.Println("⚠ stoat failed to start:", err)
		}
	}
	if !rt.cfg.Discord.Enabled && !rt.cfg.Stoat.Enabled {
		fmt.Println("no chat platforms configured — the web panel and `systemc chat` still work")
		fmt.Println("run `systemc setup` to add Discord or Stoat")
	}

	if rt.cfg.Web.Enabled {
		server := web.New(rt.cfg, rt.bus, rt.agent, rt.sessions, rt.memory,
			rt.registry, rt.apprs, rt.agent.Integrat, rt.provider, rt.rate)
		go func() {
			if err := server.Start(ctx); err != nil {
				fmt.Println("⚠ web panel:", err)
			}
		}()
		go func() {
			time.Sleep(300 * time.Millisecond)
			fmt.Println("web panel:", server.URL(), " (token: "+masked(rt.cfg.Web.Token)+")")
		}()
	}

	<-ctx.Done()
	fmt.Println("\nshutting down…")
	return nil
}
