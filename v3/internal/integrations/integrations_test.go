package integrations

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// copyPack copies the example dice pack into a temp integrations dir.
func copyPack(t *testing.T) string {
	t.Helper()
	src := "../../examples/integrations/dice"
	dst := filepath.Join(t.TempDir(), "integrations")
	if err := os.MkdirAll(filepath.Join(dst, "dice"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"integration.json", "server.py"} {
		raw, err := os.ReadFile(filepath.Join(src, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, "dice", name), raw, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dst
}

// The full lifecycle: discover → enable → start (MCP handshake) →
// list tools → call a tool → stop.
func TestPackLifecycle(t *testing.T) {
	dir := copyPack(t)

	mgr, err := Load([]string{dir}, []string{"dice"},
		map[string]map[string]string{"dice": {"DICE_DEFAULT_SIDES": "20"}})
	if err != nil {
		t.Fatal(err)
	}
	packs := mgr.Packs()
	if len(packs) != 1 || packs[0].Manifest.Name != "dice" {
		t.Fatalf("expected the dice pack, got %+v", packs)
	}
	if !packs[0].Enabled {
		t.Fatal("dice should be enabled")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	reports := mgr.Start(ctx)
	if len(reports) != 1 || !contains(reports[0], "enabled: dice (1 tools)") {
		t.Fatalf("start reports = %v", reports)
	}

	// Tool schema made it through the MCP handshake.
	schemas := mgr.Schemas()
	if len(schemas) != 1 || schemas[0].Name != "roll_dice" {
		t.Fatalf("schemas = %+v", schemas)
	}
	if !mgr.Owns("roll_dice") || mgr.Owns("nope") {
		t.Fatal("Owns() is wrong")
	}

	// Call the tool for real through the pack process.
	out, err := mgr.Call(ctx, "roll_dice", map[string]any{"sides": float64(20)})
	if err != nil {
		t.Fatal("call failed:", err)
	}
	result, ok := out.(map[string]any)
	if !ok {
		t.Fatalf("unexpected result type %T: %v", out, out)
	}
	if sides, _ := result["sides"].(float64); int(sides) != 20 {
		t.Fatalf("sides = %v, want 20", result["sides"])
	}
	roll, _ := result["roll"].(float64)
	if roll < 1 || roll > 20 {
		t.Fatalf("roll %v outside 1..20", roll)
	}

	// A second call reuses the same pack process (no restart).
	p1, _ := mgr.Call(ctx, "roll_dice", nil) // nil args → default sides (20 from settings)
	if _, ok := p1.(map[string]any); !ok {
		t.Fatalf("default-sides call failed: %v", p1)
	}

	// Unknown tool → clean error, not a crash.
	if _, err := mgr.Call(ctx, "nope", nil); err == nil {
		t.Fatal("calling an unknown tool should error")
	}

	// The prompt section is exposed for the system prompt.
	if p := mgr.Prompt(); !contains(p, "Dice Roller") {
		t.Fatalf("prompt = %q", p)
	}

	mgr.Stop()
}

// A failing pack (bad command) is reported, never fatal.
func TestBrokenPackIsReportedNotFatal(t *testing.T) {
	dir := t.TempDir()
	broken := filepath.Join(dir, "broken")
	if err := os.MkdirAll(broken, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{"name":"broken","command":["definitely-not-a-real-binary-xyz"]}`
	if err := os.WriteFile(filepath.Join(broken, "integration.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	mgr, err := Load([]string{dir}, []string{"broken"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	reports := mgr.Start(ctx)
	if len(reports) != 1 || !contains(reports[0], "failed to start") {
		t.Fatalf("expected a failure report, got %v", reports)
	}
	// The healthy surface still works: no schemas, no panic.
	if len(mgr.Schemas()) != 0 {
		t.Fatal("broken pack must contribute no tools")
	}
}

// Settings injected as env: the pack reads DICE_DEFAULT_SIDES.
func TestSettingsInjectAsEnv(t *testing.T) {
	dir := copyPack(t)
	mgr, err := Load([]string{dir}, []string{"dice"},
		map[string]map[string]string{"dice": {"DICE_DEFAULT_SIDES": "100"}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	mgr.Start(ctx)
	out, err := mgr.Call(ctx, "roll_dice", nil)
	if err != nil {
		t.Fatal(err)
	}
	result := out.(map[string]any)
	if sides, _ := result["sides"].(float64); int(sides) != 100 {
		t.Fatalf("settings were not injected: sides = %v, want 100", result["sides"])
	}
	mgr.Stop()
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}
