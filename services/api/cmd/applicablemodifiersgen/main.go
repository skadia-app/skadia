package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/applicablemodifiers"
	"github.com/skadia-app/skadia/services/api/internal/codegen"
	"github.com/skadia-app/skadia/services/api/internal/sporttaxgen"
)

const regenerationHint = "applicablemodifiersgen to regenerate"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	// Per-subsystem flags (single-subsystem mode).
	subsystem := flag.String("subsystem", "", "subsystem name (snake_case, e.g. gear)")
	exportPrefix := flag.String("export-prefix", "", "PascalCase export prefix for generated symbols (e.g. Gear)")
	goOut := flag.String("go-out", "", "path to write generated Go file (optional)")
	tsOut := flag.String("ts-out", "", "path to write generated TypeScript file (optional)")

	// Shared flags.
	source := flag.String("source", "", "path to modifiers.yaml (sport-taxonomy)")
	check := flag.Bool("check", false, "verify generated outputs are current instead of writing them")

	// Registry/bulk flags (--all mode).
	all := flag.Bool("all", false, "generate all subsystems from the registry")
	registry := flag.String("registry", "", "path to subsystems.yaml registry (required with --all)")
	repoRoot := flag.String("repo-root", "", "repo root path; go_out/ts_out in registry are relative to this (required with --all)")
	knownSubsystemsOut := flag.String("known-subsystems-out", "", "path to write generated knownSubsystems Go file")
	schemaEnumOut := flag.String("schema-enum-out", "", "path to write generated subsystems enum JSONSchema fragment")
	registrySchema := flag.String("registry-schema", "", "path to canonical subsystem registry JSONSchema (required with --schema-embed-out)")
	schemaEmbedOut := flag.String("schema-embed-out", "", "path to write the embedded copy of the subsystem registry schema (kept in sync with --registry-schema)")

	flag.Parse()

	if *source == "" {
		return fmt.Errorf("--source is required")
	}

	if *all {
		return runAll(*source, *registry, *repoRoot, *knownSubsystemsOut, *schemaEnumOut, *registrySchema, *schemaEmbedOut, *check)
	}
	return runSingle(*source, *subsystem, *exportPrefix, *goOut, *tsOut, *check)
}

// runSingle is the original single-subsystem generation mode.
func runSingle(source, subsystem, exportPrefix, goOut, tsOut string, check bool) error {
	if subsystem == "" {
		return fmt.Errorf("--subsystem is required")
	}
	if exportPrefix == "" {
		return fmt.Errorf("--export-prefix is required")
	}

	keys, err := applicablemodifiers.LoadForSubsystem(source, subsystem)
	if err != nil {
		return fmt.Errorf("load: %w", err)
	}

	var goRendered []byte
	if goOut != "" {
		rendered, err := applicablemodifiers.RenderGo(subsystem, exportPrefix, keys)
		if err != nil {
			return fmt.Errorf("render Go: %w", err)
		}
		goRendered = []byte(rendered)
	}

	var tsRendered []byte
	if tsOut != "" {
		rendered, err := applicablemodifiers.RenderTS(exportPrefix, keys)
		if err != nil {
			return fmt.Errorf("render TS: %w", err)
		}
		tsRendered = []byte(rendered)
	}

	if check {
		var outputs []codegen.Output
		if goOut != "" {
			outputs = append(outputs, codegen.Output{Path: goOut, Want: goRendered})
		}
		if tsOut != "" {
			outputs = append(outputs, codegen.Output{Path: tsOut, Want: tsRendered})
		}
		return codegen.CheckFiles(outputs, regenerationHint)
	}

	if goOut != "" {
		if err := os.WriteFile(goOut, goRendered, 0o644); err != nil {
			return fmt.Errorf("write Go output: %w", err)
		}
	}
	if tsOut != "" {
		if err := os.WriteFile(tsOut, tsRendered, 0o644); err != nil {
			return fmt.Errorf("write TS output: %w", err)
		}
	}
	return nil
}

// runAll generates all subsystems from the registry YAML, and optionally writes
// the knownSubsystems Go file and the subsystems enum JSONSchema fragment.
// repoRoot is prepended to repo-relative go_out/ts_out paths from the registry.
func runAll(source, registryPath, repoRoot, knownSubsystemsOut, schemaEnumOut, registrySchema, schemaEmbedOut string, check bool) error {
	if registryPath == "" {
		return fmt.Errorf("--registry is required with --all")
	}
	if repoRoot == "" {
		return fmt.Errorf("--repo-root is required with --all")
	}

	subs, err := applicablemodifiers.LoadSubsystemRegistry(registryPath)
	if err != nil {
		return fmt.Errorf("load registry: %w", err)
	}

	var failures []string

	// Generate per-subsystem files.
	for _, sub := range subs {
		goOut := absPath(repoRoot, sub.GoOut)
		tsOut := absPath(repoRoot, sub.TSOut)
		if err := runSingle(source, sub.Name, sub.TSExportPrefix, goOut, tsOut, check); err != nil {
			failures = append(failures, fmt.Sprintf("subsystem %s: %v", sub.Name, err))
		}
	}

	// Generate knownSubsystems Go file.
	if knownSubsystemsOut != "" {
		rendered, err := sporttaxgen.RenderKnownSubsystems(subs)
		if err != nil {
			failures = append(failures, fmt.Sprintf("render knownSubsystems: %v", err))
		} else if check {
			if err := checkFile(knownSubsystemsOut, []byte(rendered)); err != nil {
				failures = append(failures, err.Error())
			}
		} else {
			if err := os.WriteFile(knownSubsystemsOut, []byte(rendered), 0o644); err != nil {
				failures = append(failures, fmt.Sprintf("write knownSubsystems: %v", err))
			}
		}
	}

	// Generate subsystems enum JSONSchema fragment.
	if schemaEnumOut != "" {
		rendered, err := sporttaxgen.RenderSubsystemsEnumFragment(subs)
		if err != nil {
			failures = append(failures, fmt.Sprintf("render schema enum fragment: %v", err))
		} else if check {
			if err := checkFile(schemaEnumOut, []byte(rendered)); err != nil {
				failures = append(failures, err.Error())
			}
		} else {
			if err := os.WriteFile(schemaEnumOut, []byte(rendered), 0o644); err != nil {
				failures = append(failures, fmt.Sprintf("write schema enum fragment: %v", err))
			}
		}
	}

	// Sync the embedded copy of the subsystem registry schema from the canonical source.
	if schemaEmbedOut != "" {
		if registrySchema == "" {
			failures = append(failures, "--registry-schema is required with --schema-embed-out")
		} else {
			canonical, err := os.ReadFile(registrySchema)
			if err != nil {
				failures = append(failures, fmt.Sprintf("read canonical registry schema: %v", err))
			} else if check {
				if err := checkFile(schemaEmbedOut, canonical); err != nil {
					failures = append(failures, err.Error())
				}
			} else {
				if err := os.WriteFile(schemaEmbedOut, canonical, 0o644); err != nil {
					failures = append(failures, fmt.Sprintf("write schema embed: %v", err))
				}
			}
		}
	}

	if len(failures) > 0 {
		return fmt.Errorf("generated files are stale:\n\n%s", strings.Join(failures, "\n\n"))
	}
	return nil
}

// absPath returns filepath.Join(root, rel) when rel is non-empty, or "" when rel is empty.
func absPath(root, rel string) string {
	if rel == "" {
		return ""
	}
	return root + "/" + rel
}

// checkFile compares the on-disk content of path against want.
// Returns an error with a unified diff if they differ.
func checkFile(path string, want []byte) error {
	return codegen.CheckFile(path, want, regenerationHint)
}
