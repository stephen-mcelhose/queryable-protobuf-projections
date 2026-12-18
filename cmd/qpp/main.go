package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/codecs"
	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/codegen"
	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/projection"
	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/protoadapter"
	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/query/aip160"
)

func main() {
	root := &cobra.Command{
		Use:   "qpp",
		Short: "Queryable Protobuf Projections: Contract-Preserving Compaction CLI",
		Long: "Compile any protobuf FileDescriptorSet (.pb) + fail-closed ADR-0003 sidecar manifest " +
			"into a compact, self-describing QPP binary projection, query via AIP-160, or generate " +
			"a typed Go/Python projection library + thin CLI + operator RUNBOOK.md.",
		SilenceUsage: true,
	}
	root.AddCommand(newInitCmd(), newValidateCmd(), newEncodeCmd(), newSearchCmd(), newGenCmd())
	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func newInitCmd() *cobra.Command {
	var descPath, rootMsg, profile, outPath string
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Walk a FileDescriptorSet (.pb) and scaffold a fail-closed ADR-0003 manifest (all IGNORED) with strategy hints",
		Example: "  qpp init --descriptor examples/telemetry/telemetry.pb \\\n" +
			"    --root TelemetryEvent --profile telemetry_demo --out manifest.json",
		RunE: func(cmd *cobra.Command, args []string) error {
			tree, err := protoadapter.LoadSchemaTree(descPath, rootMsg)
			if err != nil {
				return err
			}
			manifest, hints := codegen.InitManifest(tree, profile)
			raw, err := json.MarshalIndent(manifest, "", "  ")
			if err != nil {
				return err
			}
			if outPath != "" && outPath != "-" {
				if err := os.WriteFile(outPath, append(raw, '\n'), 0o644); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Wrote fail-closed scaffold (%d fields, all IGNORED) to %s\n\n", len(hints), outPath)
				printHints(cmd.OutOrStdout(), hints)
				return nil
			}
			if _, err := cmd.OutOrStdout().Write(append(raw, '\n')); err != nil {
				return err
			}
			printHints(cmd.ErrOrStderr(), hints)
			return nil
		},
	}
	cmd.Flags().StringVar(&descPath, "descriptor", "", "Path to compiled protobuf FileDescriptorSet (.pb) (required)")
	cmd.Flags().StringVar(&rootMsg, "root", "", "Root protobuf message name (required)")
	cmd.Flags().StringVar(&profile, "profile", "", "Projection profile name")
	cmd.Flags().StringVar(&outPath, "out", "-", "Output path for scaffold manifest.json ('-' or empty for stdout)")
	_ = cmd.MarkFlagRequired("descriptor")
	_ = cmd.MarkFlagRequired("root")
	return cmd
}

func printHints(w io.Writer, hints []codegen.FieldHint) {
	fmt.Fprintln(w, "Discovered Fields & Suggested Strategies (flip only the fields your access patterns need):")
	for _, h := range hints {
		fmt.Fprintf(w, "  %-38s -> %-26s (%s)\n", h.ProtoPath, h.SuggestedStrategy, h.Reason)
	}
}

func newValidateCmd() *cobra.Command {
	var descPath, manifestPath, rootMsg string
	cmd := &cobra.Command{
		Use:   "validate",
		Short: "Fail-closed validation of an ADR-0003 sidecar manifest against a FileDescriptorSet",
		RunE: func(cmd *cobra.Command, args []string) error {
			plan, err := loadAndCompile(cmd, descPath, manifestPath, rootMsg)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "OK: profile=%s root=%s visited=%d active_cols=%d derived=%d ignored=%d\n",
				plan.Profile, plan.RootShortName, plan.VisitedProtoFields,
				len(plan.Columns), len(plan.DerivedPaths), len(plan.IgnoredPaths))
			return nil
		},
	}
	cmd.Flags().StringVar(&descPath, "descriptor", "", "Path to FileDescriptorSet (.pb) (required)")
	cmd.Flags().StringVar(&manifestPath, "manifest", "-", "Path to ADR-0003 manifest (.json) ('-' for stdin)")
	cmd.Flags().StringVar(&rootMsg, "root", "", "Optional root message override")
	_ = cmd.MarkFlagRequired("descriptor")
	return cmd
}

func newEncodeCmd() *cobra.Command {
	var descPath, manifestPath, inputPath, outPath, rootMsg, jsonKey string
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "encode",
		Short: "Encode JSON/JSONL records into a self-describing QPP binary projection",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runEncode(cmd, descPath, manifestPath, inputPath, outPath, rootMsg, jsonKey, dryRun)
		},
	}
	cmd.Flags().StringVar(&descPath, "descriptor", "", "Path to FileDescriptorSet (.pb) (required)")
	cmd.Flags().StringVar(&manifestPath, "manifest", "", "Path to ADR-0003 manifest (.json) (required)")
	cmd.Flags().StringVar(&inputPath, "input", "-", "Path to JSON/JSONL corpus ('-' for stdin)")
	cmd.Flags().StringVar(&outPath, "out", "", "Output path for QPP .bin artifact ('-' for stdout)")
	cmd.Flags().StringVar(&jsonKey, "json-key", "records", "Top-level JSON array key when input is a wrapper object")
	cmd.Flags().StringVar(&rootMsg, "root", "", "Optional root message override")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Encode and report byte counts without writing output")
	_ = cmd.MarkFlagRequired("descriptor")
	_ = cmd.MarkFlagRequired("manifest")
	return cmd
}

func runEncode(cmd *cobra.Command, descPath, manifestPath, inputPath, outPath, rootMsg, jsonKey string, dryRun bool) error {
	if manifestPath == "-" && (inputPath == "" || inputPath == "-") {
		return fmt.Errorf("--manifest and --input cannot both read from stdin ('-')")
	}
	plan, err := loadAndCompile(cmd, descPath, manifestPath, rootMsg)
	if err != nil {
		return err
	}
	r, closeFn, err := openInput(cmd, inputPath)
	if err != nil {
		return err
	}
	defer closeFn()
	records, err := projection.ReadRecords(r, jsonKey)
	if err != nil {
		return err
	}
	t0 := time.Now()
	res, err := projection.Encode(plan, records, codecs.NewDefaultRegistry())
	if err != nil {
		return err
	}
	encMs := float64(time.Since(t0).Microseconds()) / 1000.0
	statusOut, err := writeEncodedOutput(cmd, outPath, dryRun, res.Blob)
	if err != nil {
		return err
	}
	bPerRec := float64(len(res.Blob)) / float64(max(1, len(records)))
	fmt.Fprintf(statusOut, "Encoded N=%d profile=%s bytes=%d (%.1f B/rec) encode_ms=%.1f dry_run=%v\n",
		len(records), plan.Profile, len(res.Blob), bPerRec, encMs, dryRun)
	return nil
}

func writeEncodedOutput(cmd *cobra.Command, outPath string, dryRun bool, blob []byte) (io.Writer, error) {
	if dryRun || outPath == "" {
		return cmd.OutOrStdout(), nil
	}
	if outPath == "-" {
		if _, err := cmd.OutOrStdout().Write(blob); err != nil {
			return nil, err
		}
		return cmd.ErrOrStderr(), nil
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(outPath, blob, 0o644); err != nil {
		return nil, err
	}
	return cmd.OutOrStdout(), nil
}

func newSearchCmd() *cobra.Command {
	var binPath, filterExpr, idCol string
	var limit int
	cmd := &cobra.Command{
		Use:   "search",
		Short: "Execute an AIP-160 filter query directly against a QPP binary projection",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runSearch(cmd, binPath, filterExpr, idCol, limit)
		},
	}
	cmd.Flags().StringVar(&binPath, "bin", "-", "Path to QPP .bin artifact ('-' for stdin)")
	cmd.Flags().StringVar(&filterExpr, "filter", "", "AIP-160 filter expression")
	cmd.Flags().StringVar(&idCol, "id-col", "", "UUID column path to display (empty prints 0-based row indices)")
	cmd.Flags().IntVar(&limit, "limit", 10, "Maximum matched rows to print")
	return cmd
}

func runSearch(cmd *cobra.Command, binPath, filterExpr, idCol string, limit int) error {
	r, closeFn, err := openInput(cmd, binPath)
	if err != nil {
		return err
	}
	defer closeFn()
	tDec := time.Now()
	ds, err := projection.DecodeReader(r, codecs.NewDefaultRegistry())
	if err != nil {
		return err
	}
	decMs := float64(time.Since(tDec).Microseconds()) / 1000.0

	expr, err := aip160.Compile(ds, filterExpr)
	if err != nil {
		return err
	}
	res, err := projection.Eval(ds, expr)
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "Matched %d / %d rows in %.1f us (decode=%.2f ms, profile=%s)\n",
		len(res.RowIndices), ds.RowCount, res.ElapsedMicros, decMs, ds.Profile)
	return printSearchMatches(out, ds, idCol, res.RowIndices, limit)
}

func printSearchMatches(out io.Writer, ds *projection.Dataset, idCol string, rows []int, limit int) error {
	if idCol == "" {
		for i, r := range rows {
			if i >= limit {
				break
			}
			fmt.Fprintf(out, "  row=%d\n", r)
		}
		return nil
	}
	ids, err := projection.ExtractUUIDs(ds, idCol, rows)
	if err != nil {
		return err
	}
	for i, id := range ids {
		if i >= limit {
			break
		}
		fmt.Fprintf(out, "  %s\n", id)
	}
	return nil
}

type genFlags struct {
	descPath     string
	manifestPath string
	rootMsg      string
	lang         string
	outDir       string
	pkgName      string
	importPath   string
	cliName      string
	jsonKey      string
}

func newGenCmd() *cobra.Command {
	var f genFlags
	cmd := &cobra.Command{
		Use:   "gen",
		Short: "Generate a protoset-specific library package, thin CLI wrapper, and operator RUNBOOK.md",
		Example: "  qpp gen --descriptor examples/telemetry/telemetry.pb \\\n" +
			"    --manifest examples/telemetry/manifest.json \\\n" +
			"    --lang go --out examples/telemetry/generated \\\n" +
			"    --pkg telemetryqpp --cli telemetry-qpp --json-key events \\\n" +
			"    --import-path github.com/stephen-mcelhose/queryable-protobuf-projections/examples/telemetry/generated/telemetryqpp",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runGen(cmd, f)
		},
	}
	cmd.Flags().StringVar(&f.descPath, "descriptor", "", "Path to FileDescriptorSet (.pb) (required)")
	cmd.Flags().StringVar(&f.manifestPath, "manifest", "", "Path to ADR-0003 manifest (.json) (required)")
	cmd.Flags().StringVar(&f.rootMsg, "root", "", "Optional root message override")
	cmd.Flags().StringVar(&f.lang, "lang", "go", "Target language: go | python")
	cmd.Flags().StringVar(&f.outDir, "out", "", "Output directory for generated code (required)")
	cmd.Flags().StringVar(&f.pkgName, "pkg", "qppgen", "Generated Go package name or Python module prefix")
	cmd.Flags().StringVar(&f.importPath, "import-path", "", "Full Go import path of generated library package (required for --lang=go)")
	cmd.Flags().StringVar(&f.cliName, "cli", "qpp-tool", "Generated Cobra CLI command/binary name")
	cmd.Flags().StringVar(&f.jsonKey, "json-key", "records", "Top-level JSON array key for generated encode command")
	_ = cmd.MarkFlagRequired("descriptor")
	_ = cmd.MarkFlagRequired("manifest")
	_ = cmd.MarkFlagRequired("out")
	return cmd
}

func runGen(cmd *cobra.Command, f genFlags) error {
	plan, err := loadAndCompile(cmd, f.descPath, f.manifestPath, f.rootMsg)
	if err != nil {
		return err
	}
	switch f.lang {
	case "go":
		return runGenGo(plan, f)
	case "python":
		return runGenPython(plan, f)
	default:
		return fmt.Errorf("unsupported --lang %q (expected 'go' or 'python')", f.lang)
	}
}

func runGenGo(plan projection.CompiledPlan, f genFlags) error {
	if f.importPath == "" {
		return fmt.Errorf("--import-path is required when --lang=go")
	}
	gen, err := codegen.GenerateGo(plan, codegen.GoGenOptions{
		PackageName: f.pkgName,
		ImportPath:  f.importPath,
		CLIName:     f.cliName,
		JSONRootKey: f.jsonKey,
	})
	if err != nil {
		return err
	}
	pkgDir := filepath.Join(f.outDir, f.pkgName)
	cmdDir := filepath.Join(f.outDir, "cmd", f.cliName)
	files := []struct {
		dir  string
		path string
		body string
		mode os.FileMode
	}{
		{pkgDir, filepath.Join(pkgDir, "projection.go"), gen.LibraryFile, 0o644},
		{cmdDir, filepath.Join(cmdDir, "main.go"), gen.CLIFile, 0o644},
		{f.outDir, filepath.Join(f.outDir, "RUNBOOK.md"), gen.RunbookFile, 0o644},
	}
	for _, wf := range files {
		if err := writeFileWithDir(wf.dir, wf.path, wf.body, wf.mode); err != nil {
			return err
		}
	}
	fmt.Printf("Generated Go library (%s), Cobra CLI (%s), and RUNBOOK.md under %s\n",
		filepath.Join(pkgDir, "projection.go"), filepath.Join(cmdDir, "main.go"), f.outDir)
	return nil
}

func runGenPython(plan projection.CompiledPlan, f genFlags) error {
	mod := f.pkgName
	if mod == "" {
		mod = plan.Profile
	}
	gen, err := codegen.GeneratePython(plan, codegen.PythonGenOptions{ModuleName: mod})
	if err != nil {
		return err
	}
	pyDir := filepath.Join(f.outDir, "python")
	libPath := filepath.Join(pyDir, mod+"_projection.py")
	cliPath := filepath.Join(pyDir, mod+"_cli.py")
	if err := writeFileWithDir(pyDir, libPath, gen.LibraryFile, 0o644); err != nil {
		return err
	}
	if err := writeFileWithDir(pyDir, cliPath, gen.CLIFile, 0o755); err != nil {
		return err
	}
	fmt.Printf("Generated Python library (%s) and stdlib argparse CLI (%s)\n", libPath, cliPath)
	return nil
}

func writeFileWithDir(dir, path, body string, mode os.FileMode) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(body), mode)
}

func openInput(cmd *cobra.Command, path string) (io.Reader, func(), error) {
	if path == "" || path == "-" {
		return cmd.InOrStdin(), func() {}, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	return f, func() { _ = f.Close() }, nil
}

func loadAndCompile(cmd *cobra.Command, descPath string, manifestPath string, rootOverride string) (projection.CompiledPlan, error) {
	r, closeFn, err := openInput(cmd, manifestPath)
	if err != nil {
		return projection.CompiledPlan{}, fmt.Errorf("read manifest %q: %w", manifestPath, err)
	}
	defer closeFn()
	rawManifest, err := io.ReadAll(r)
	if err != nil {
		return projection.CompiledPlan{}, fmt.Errorf("read manifest %q: %w", manifestPath, err)
	}
	var manifest projection.Manifest
	if err := json.Unmarshal(rawManifest, &manifest); err != nil {
		return projection.CompiledPlan{}, fmt.Errorf("unmarshal manifest: %w", err)
	}
	root := manifest.RootMessage
	if rootOverride != "" {
		root = rootOverride
	}
	tree, err := protoadapter.LoadSchemaTree(descPath, root)
	if err != nil {
		return projection.CompiledPlan{}, err
	}
	return projection.CompilePlan(tree, manifest, codecs.NewDefaultRegistry())
}
