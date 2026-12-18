package codegen

import (
	"fmt"
	"strings"

	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/projection"
)

// PythonGenOptions configures Python library + stdlib argparse CLI generation.
type PythonGenOptions struct {
	ModuleName string // e.g. "telemetry_qpp"
}

// GeneratedPython holds the generated Python library module and thin argparse CLI.
type GeneratedPython struct {
	LibraryFile string // <module>_projection.py
	CLIFile     string // <module>_cli.py
}

// GeneratePython generates a typed Python library module and a thin stdlib argparse CLI wrapper.
func GeneratePython(plan projection.CompiledPlan, opts PythonGenOptions) (GeneratedPython, error) {
	if opts.ModuleName == "" {
		opts.ModuleName = strings.ToLower(plan.Profile)
	}
	data := buildTemplateData(plan)
	data.ModuleName = opts.ModuleName

	libSrc, err := executeTemplate("py_lib.py.tmpl", data)
	if err != nil {
		return GeneratedPython{}, fmt.Errorf("render python library: %w", err)
	}
	cliSrc, err := executeTemplate("py_cli.py.tmpl", data)
	if err != nil {
		return GeneratedPython{}, fmt.Errorf("render python cli: %w", err)
	}
	return GeneratedPython{
		LibraryFile: libSrc,
		CLIFile:     cliSrc,
	}, nil
}

func toSnake(path string) string {
	return strings.NewReplacer(".", "_", "-", "_", ":", "_").Replace(strings.ToLower(path))
}
