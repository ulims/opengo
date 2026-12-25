package main

import (
	"flag"
	"go/types"
	"os"
	"slices"
	"strings"
	"testing"

	"golang.org/x/mod/module"
)

var updateV1 = flag.Bool("update-v1", false, "rewrite reviewed v1 candidate API")

// Keep the baseline additive. Published releases also use apidiff, which
// checks compatibility of relationships between exported types.
func TestV1Surface(t *testing.T) {
	api, err := loadAPI("../..", os.Environ(), module.Version{Path: core})
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, p := range api.Packages {
		q := types.RelativeTo(p)
		add := func(s string) { lines = append(lines, p.Path()+" "+s) }
		for _, name := range p.Scope().Names() {
			obj := p.Scope().Lookup(name)
			if !obj.Exported() {
				continue
			}
			sig := types.ObjectString(obj, q)
			if c, ok := obj.(*types.Const); ok {
				sig += " = " + c.Val().ExactString()
			}
			if tn, ok := obj.(*types.TypeName); ok && !tn.IsAlias() {
				n := tn.Type().(*types.Named)
				if st, ok := n.Underlying().(*types.Struct); ok {
					sig = strings.SplitN(sig, " struct{", 2)[0] + " struct"
					for i := 0; i < st.NumFields(); i++ {
						field := st.Field(i)
						if field.Exported() {
							add(name + "." + types.ObjectString(field, q) + " tag=" + st.Tag(i))
						}
					}
				}
				for i := 0; i < n.NumMethods(); i++ {
					if m := n.Method(i); m.Exported() {
						add(types.ObjectString(m, q))
					}
				}
			}
			add(sig)
		}
	}
	slices.Sort(lines)
	const path = "testdata/v1.api"
	if *updateV1 {
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(strings.ReplaceAll(string(b), "\r\n", "\n")), "\n") {
		if _, ok := slices.BinarySearch(lines, line); !ok {
			t.Errorf("missing v1 declaration: %s", line)
		}
	}
}
