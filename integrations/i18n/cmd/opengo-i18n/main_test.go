package main

import (
	"bytes"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtractAndCheck(t *testing.T) {
	dir := t.TempDir()
	write := func(name, s string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("app.go", `package app
 import tr "github.com/ulims/opengo/integrations/i18n"
 func f(){tr.T(c,"hi");tr.Plural(c,"cart",2);tr.Translate(ctx,"worker",nil,nil);c.Success(200,"ok",nil);t.T(c,"skip");tr.T(c,dynamic)}`)
	write("app_test.go", "invalid")
	var out bytes.Buffer
	if err := run([]string{dir}, &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "{\n  \"cart\": \"\",\n  \"hi\": \"\",\n  \"ok\": \"\",\n  \"worker\": \"\"\n}\n" {
		t.Fatal(out.String())
	}
	args := []string{"-check", "-dir", dir, dir}
	write("en.json", `{"hi":"hello"}`)
	out.Reset()
	if err := run(args, &out); err == nil || !strings.Contains(out.String(), "worker") {
		t.Fatal(out.String(), err)
	}
	write("en.json", `{"hi":"hello","cart":"items","ok":"success","worker":"work"}`)
	if err := run(args, &out); err != nil {
		t.Fatal(err)
	}
}

func TestExtractCodesAndRules(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "app.go", `package app
 import og "github.com/ulims/opengo"
 type Order struct{ Email string "validate:\"required,email,min=3\"" }
 func f(){og.NewError(404,"ResourceNotFoundException","missing"); c.SuccessMeta(200,"orders",data,meta)}`, 0)
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]string{}
	extract(file, keys)
	for _, id := range []string{"error.NOT_FOUND", "error.VALIDATION_FAILED", "orders", "validation.required", "validation.email", "validation.min"} {
		if _, ok := keys[id]; !ok {
			t.Fatalf("missing %q from %v", id, keys)
		}
	}
}
