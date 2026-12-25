// Command opengo-i18n extracts literal message IDs or checks catalog coverage.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"

	"github.com/ulims/opengo"
	"github.com/ulims/opengo/integrations/i18n"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, w io.Writer) error {
	flags := flag.NewFlagSet("opengo-i18n", flag.ContinueOnError)
	check := flags.Bool("check", false, "report direct coverage and fail on missing translations")
	dir := flags.String("dir", "locales", "catalog directory")
	def := flags.String("default", "en", "default locale")
	if err := flags.Parse(args); err != nil {
		return err
	}
	roots := flags.Args()
	if len(roots) == 0 {
		roots = []string{"."}
	}
	keys := map[string]string{}
	for _, root := range roots {
		if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if path != root && (d.Name() == "vendor" || strings.HasPrefix(d.Name(), ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			extract(file, keys)
			return nil
		}); err != nil {
			return err
		}
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if !*check {
		return enc.Encode(keys)
	}
	c, err := i18n.New(i18n.Config{Directory: *dir, DefaultLocale: *def})
	if err != nil {
		return err
	}
	var ids []string
	for k := range keys {
		ids = append(ids, k)
	}
	rows := c.Coverage(ids...)
	if err := enc.Encode(rows); err != nil {
		return err
	}
	for _, r := range rows {
		if len(r.Missing) > 0 {
			return fmt.Errorf("incomplete translation coverage")
		}
	}
	return nil
}

func literal(expr ast.Expr) string {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return ""
	}
	value, _ := strconv.Unquote(lit.Value)
	return value
}

func extract(file *ast.File, keys map[string]string) {
	const core = "github.com/ulims/opengo"
	const addon = core + "/integrations/i18n"
	aliases := map[string]string{}
	for _, spec := range file.Imports {
		imp := literal(spec.Path)
		if imp != addon && imp != core {
			continue
		}
		name := filepath.Base(imp)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		aliases[name] = imp
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.Field:
			if v.Tag == nil {
				return true
			}
			rules := reflect.StructTag(literal(v.Tag)).Get("validate")
			if rules == "" || rules == "-" {
				return true
			}
			for _, raw := range strings.Split(rules, ",") {
				rule, _, _ := strings.Cut(strings.TrimSpace(raw), "=")
				if rule != "" && rule != "omitempty" && rule != "dive" {
					keys["validation."+rule] = ""
					keys["error.VALIDATION_FAILED"] = ""
				}
			}
		case *ast.CallExpr:
			sel, ok := v.Fun.(*ast.SelectorExpr)
			if !ok || len(v.Args) < 2 {
				return true
			}
			key := literal(v.Args[1])
			if key == "" {
				return true
			}
			imp := ""
			if id, ok := sel.X.(*ast.Ident); ok {
				imp = aliases[id.Name]
			}
			switch sel.Sel.Name {
			case "T", "Plural", "Translate":
				if imp == addon {
					keys[key] = ""
				}
			case "Success", "SuccessMeta":
				keys[key] = ""
			case "NewError":
				if imp == core {
					keys["error."+opengo.NormalizeErrorCode(key)] = ""
				}
			}
		}
		return true
	})
}
