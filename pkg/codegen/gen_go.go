package codegen

import (
	"fmt"
	"go/format"
	"strings"
	"unicode"

	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/projection"
)

// GoGenOptions configures Go library + Cobra CLI + Runbook generation.
type GoGenOptions struct {
	PackageName string // Go package name for generated library (e.g., "telemetryqpp")
	ImportPath  string // Full Go import path of the generated library package
	CLIName     string // Binary name for thin Cobra wrapper (e.g., "telemetry-qpp")
	JSONRootKey string // Wrapper key in JSON corpora (default: "records")
}

// GeneratedGo holds formatted Go source files and a tailored RUNBOOK.md.
type GeneratedGo struct {
	LibraryFile string // <pkg>/projection.go
	CLIFile     string // cmd/<cli>/main.go
	RunbookFile string // RUNBOOK.md
}

type activeField struct {
	Col       projection.ColumnSpec
	GoName    string
	FlagName  string
	IsChild   bool
	TableName string
}

// GenerateGo generates a typed Go library package, a thin Cobra CLI wrapper,
// and an operator RUNBOOK.md tailored to plan.
func GenerateGo(plan projection.CompiledPlan, opts GoGenOptions) (GeneratedGo, error) {
	if opts.PackageName == "" {
		opts.PackageName = sanitizeIdent(strings.ToLower(plan.Profile))
	}
	if opts.CLIName == "" {
		opts.CLIName = strings.ReplaceAll(strings.ToLower(plan.Profile), "_", "-")
	}
	if opts.JSONRootKey == "" {
		opts.JSONRootKey = "records"
	}

	data := buildTemplateData(plan)
	data.PackageName = opts.PackageName
	data.ImportPath = opts.ImportPath
	data.CLIName = opts.CLIName
	data.JSONRootKey = opts.JSONRootKey

	libSrc, err := renderFormattedGo("go_lib.go.tmpl", data)
	if err != nil {
		return GeneratedGo{}, fmt.Errorf("render go library: %w", err)
	}
	cliSrc, err := renderFormattedGo("go_cli.go.tmpl", data)
	if err != nil {
		return GeneratedGo{}, fmt.Errorf("render go cli: %w", err)
	}
	runbook, err := executeTemplate("runbook.md.tmpl", data)
	if err != nil {
		return GeneratedGo{}, fmt.Errorf("render runbook: %w", err)
	}

	return GeneratedGo{
		LibraryFile: libSrc,
		CLIFile:     cliSrc,
		RunbookFile: runbook,
	}, nil
}

func renderFormattedGo(tmplName string, data templateData) (string, error) {
	raw, err := executeTemplate(tmplName, data)
	if err != nil {
		return "", err
	}
	formatted, err := format.Source([]byte(raw))
	if err != nil {
		return "", fmt.Errorf("gofmt %s: %w\n%s", tmplName, err, raw)
	}
	return string(formatted), nil
}

func collectActiveFields(plan projection.CompiledPlan) ([]activeField, string) {
	var out []activeField
	var idCol string
	for _, col := range plan.Columns {
		if col.RepeatedRoot == "" && col.Strategy == projection.StrategyUUID && idCol == "" {
			idCol = col.ProtoPath
		}
		af := activeField{
			Col:      col,
			GoName:   toPascal(col.ProtoPath),
			FlagName: toKebab(col.ProtoPath),
			IsChild:  col.RepeatedRoot != "",
		}
		if col.RepeatedRoot != "" {
			if col.SubtableBranch != "" {
				af.TableName = col.RepeatedRoot + ":" + col.SubtableBranch
			} else {
				af.TableName = col.RepeatedRoot
			}
		}
		out = append(out, af)
	}
	return out, idCol
}

func toPascal(path string) string {
	parts := strings.FieldsFunc(path, func(r rune) bool {
		return r == '.' || r == '_' || r == '-' || r == ':'
	})
	var sb strings.Builder
	for _, p := range parts {
		if p == "" {
			continue
		}
		lower := strings.ToLower(p)
		if lower == "id" {
			sb.WriteString("ID")
			continue
		}
		runes := []rune(lower)
		runes[0] = unicode.ToUpper(runes[0])
		sb.WriteString(string(runes))
	}
	return sb.String()
}

func toKebab(path string) string {
	return strings.NewReplacer(".", "-", "_", "-", ":", "-").Replace(strings.ToLower(path))
}

func sanitizeIdent(s string) string {
	var sb strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			sb.WriteRune(unicode.ToLower(r))
		}
	}
	if sb.Len() == 0 {
		return "qppgen"
	}
	return sb.String()
}
