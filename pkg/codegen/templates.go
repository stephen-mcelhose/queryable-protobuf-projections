package codegen

import (
	"bytes"
	"embed"
	"fmt"
	"strings"
	"text/template"

	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/projection"
)

//go:embed templates/*.tmpl
var templateFS embed.FS

var parsedTemplates = template.Must(
	template.New("codegen").Funcs(template.FuncMap{
		"quote": func(s string) string { return fmt.Sprintf("%q", s) },
	}).ParseFS(templateFS, "templates/*.tmpl"),
)

type fieldKind string

const (
	kindSlice        fieldKind = "slice"
	kindTimestamp    fieldKind = "timestamp"
	kindShreddedMap  fieldKind = "shredded_map"
	kindPresenceBit  fieldKind = "presence_bit"
	kindNumeric      fieldKind = "numeric"
	kindTextResidual fieldKind = "text_residual"
)

type fieldView struct {
	ProtoPath string
	Strategy  string
	GoName    string
	FlagName  string
	PyName    string
	PyArg     string
	Kind      fieldKind
	IsChild   bool
	TableName string
}

type childTableView struct {
	TableName    string
	BranchFields []fieldView
	SharedFields []fieldView
}

type templateData struct {
	Profile       string
	RootShortName string
	IDColumn      string
	PackageName   string
	ImportPath    string
	CLIName       string
	JSONRootKey   string
	ModuleName    string
	ActiveCount   int
	DerivedCount  int
	IgnoredCount  int
	FirstIgnored  string
	Fields        []fieldView
	RootFields    []fieldView
	ChildTables   []childTableView
	KVFields      []fieldView
	NumFields     []fieldView
}

func buildTemplateData(plan projection.CompiledPlan) templateData {
	fields, idCol := collectActiveFields(plan)
	data := templateData{
		Profile:       plan.Profile,
		RootShortName: plan.RootShortName,
		IDColumn:      idCol,
		ActiveCount:   len(plan.Columns),
		DerivedCount:  len(plan.DerivedPaths),
		IgnoredCount:  len(plan.IgnoredPaths),
	}
	if len(plan.IgnoredPaths) > 0 {
		data.FirstIgnored = plan.IgnoredPaths[0]
	}

	childMap := make(map[string][]fieldView)
	var childOrder []string

	for _, f := range fields {
		fv := fieldView{
			ProtoPath: f.Col.ProtoPath,
			Strategy:  string(f.Col.Strategy),
			GoName:    f.GoName,
			FlagName:  f.FlagName,
			PyName:    toSnake(f.Col.ProtoPath),
			PyArg:     strings.ReplaceAll(f.FlagName, "-", "_"),
			Kind:      classifyFieldKind(f),
			IsChild:   f.IsChild,
			TableName: f.TableName,
		}
		data.Fields = append(data.Fields, fv)
		if fv.IsChild {
			if _, seen := childMap[fv.TableName]; !seen {
				childOrder = append(childOrder, fv.TableName)
			}
			childMap[fv.TableName] = append(childMap[fv.TableName], fv)
			if fv.Kind == kindNumeric {
				data.NumFields = append(data.NumFields, fv)
			}
		} else {
			data.RootFields = append(data.RootFields, fv)
			if fv.Kind == kindShreddedMap {
				data.KVFields = append(data.KVFields, fv)
			}
		}
	}

	for _, tbl := range childOrder {
		if !strings.Contains(tbl, ":") {
			continue
		}
		repRoot, _, _ := strings.Cut(tbl, ":")
		data.ChildTables = append(data.ChildTables, childTableView{
			TableName:    tbl,
			BranchFields: childMap[tbl],
			SharedFields: childMap[repRoot],
		})
	}
	return data
}

func classifyFieldKind(f activeField) fieldKind {
	if f.IsChild {
		switch f.Col.Strategy {
		case projection.StrategyNumeric:
			return kindNumeric
		case projection.StrategyTextResidual:
			return kindTextResidual
		default:
			return kindSlice
		}
	}
	switch f.Col.Strategy {
	case projection.StrategyTimestamp:
		return kindTimestamp
	case projection.StrategyShreddedMap:
		return kindShreddedMap
	case projection.StrategyEnum:
		if mode, _ := f.Col.Options["mode"].(string); mode == "presence_bit" {
			return kindPresenceBit
		}
		return kindSlice
	default:
		return kindSlice
	}
}

func executeTemplate(name string, data templateData) (string, error) {
	var b bytes.Buffer
	if err := parsedTemplates.ExecuteTemplate(&b, name, data); err != nil {
		return "", fmt.Errorf("execute template %q: %w", name, err)
	}
	return b.String(), nil
}
