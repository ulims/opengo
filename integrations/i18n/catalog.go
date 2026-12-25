// Package i18n adds request-scoped localization to OpenGo.
package i18n

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
	engine "github.com/nicksnyder/go-i18n/v2/i18n"
	tmpl "github.com/nicksnyder/go-i18n/v2/i18n/template"
	"github.com/ulims/opengo"
	"go.yaml.in/yaml/v3"
	"golang.org/x/text/language"
)

// Config describes trusted message catalogs. Callbacks must be concurrency-safe.
type Config struct {
	Directory     string // disk directory, or subdirectory within FS
	FS            fs.FS
	DefaultLocale string
	Locales       []string // optional allowlist; default is all discovered locales
	Fallbacks     []string // after regional parents, before DefaultLocale
	Preferred     func(*opengo.Context) string
	OnMissing     func(locale, key string) // absent in the negotiated locale, even if fallback succeeds
}

// Catalog is immutable after construction and safe to share across requests.
type Catalog struct {
	tags      []language.Tag
	matcher   language.Matcher
	requests  map[string]request
	bundles   map[string]*bundle
	fallback  []string
	preferred func(*opengo.Context) string
	missing   func(string, string)
}
type bundle struct {
	local *engine.Localizer
	keys  map[string]bool
}

func tagName(s string) (string, error) {
	t, err := language.Parse(s)
	if err != nil || t == language.Und {
		return "", fmt.Errorf("invalid locale %q", s)
	}
	return t.String(), nil
}

// New loads one <locale>.<format> per language and validates all templates.
func New(cfg Config) (*Catalog, error) {
	def, err := tagName(cfg.DefaultLocale)
	if err != nil {
		return nil, err
	}
	dir := cfg.Directory
	if dir == "" {
		dir = "."
	}
	files := cfg.FS
	if files == nil {
		files = os.DirFS(dir)
		dir = "."
	}
	entries, err := fs.ReadDir(files, dir)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ext := path.Ext(e.Name())
		switch ext {
		case ".yaml", ".yml", ".toml", ".json":
		default:
			continue
		}
		name, err := tagName(strings.TrimSuffix(e.Name(), ext))
		if err != nil {
			return nil, err
		}
		if _, ok := names[name]; ok {
			return nil, fmt.Errorf("duplicate locale %s", name)
		}
		names[name] = path.Join(dir, e.Name())
	}
	locales := cfg.Locales
	if len(locales) == 0 {
		locales = slices.Sorted(maps.Keys(names))
	}
	c := &Catalog{bundles: map[string]*bundle{}, preferred: cfg.Preferred, missing: cfg.OnMissing}
	for _, raw := range locales {
		name, err := tagName(raw)
		if err != nil {
			return nil, err
		}
		if c.bundles[name] != nil {
			return nil, fmt.Errorf("duplicate configured locale %s", name)
		}
		file, ok := names[name]
		if !ok {
			return nil, fmt.Errorf("missing catalog for %s", name)
		}
		data, err := fs.ReadFile(files, file)
		if err != nil {
			return nil, err
		}
		tag := language.Make(name)
		b, err := load(tag, file, data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		c.bundles[name] = b
		c.tags = append(c.tags, tag)
	}
	for _, raw := range append(slices.Clone(cfg.Fallbacks), def) {
		name, err := tagName(raw)
		if err != nil {
			return nil, err
		}
		if c.bundles[name] == nil {
			return nil, fmt.Errorf("unsupported fallback %s", name)
		}
		c.fallback = append(c.fallback, name)
	}
	c.matcher = language.NewMatcher(c.tags)
	c.requests = make(map[string]request, len(c.tags))
	for _, tag := range c.tags {
		name := tag.String()
		c.requests[name] = c.bind(name)
	}
	return c, nil
}

func load(tag language.Tag, file string, data []byte) (*bundle, error) {
	formats := map[string]engine.UnmarshalFunc{"yaml": yaml.Unmarshal, "yml": yaml.Unmarshal, "toml": toml.Unmarshal}
	parsed, err := engine.ParseMessageFileBytes(data, file, formats)
	if err != nil {
		return nil, err
	}
	if len(parsed.Messages) == 0 {
		return nil, errors.New("empty catalog")
	}
	b := engine.NewBundle(tag)
	keys := map[string]bool{}
	parser := &tmpl.TextParser{Option: "missingkey=error"}
	for _, m := range parsed.Messages {
		if strings.TrimSpace(m.ID) == "" || keys[m.ID] || strings.TrimSpace(m.Other) == "" {
			return nil, fmt.Errorf("invalid, duplicate or empty message %q (other is required)", m.ID)
		}
		keys[m.ID] = true
		for _, form := range []*string{&m.Zero, &m.One, &m.Two, &m.Few, &m.Many, &m.Other} {
			if *form == "" {
				*form = m.Other
				continue
			}
			if _, err := parser.Parse(*form, m.LeftDelim, m.RightDelim); err != nil {
				return nil, fmt.Errorf("%s: %w", m.ID, err)
			}
		}
	}
	if err := b.AddMessages(tag, parsed.Messages...); err != nil {
		return nil, err
	}
	return &bundle{engine.NewLocalizer(b, tag.String()), keys}, nil
}

// Coverage describes direct translations, excluding fallback hits.
type Coverage struct {
	Locale            string
	Translated, Total int
	Missing           []string
}

// Coverage checks the union of catalog keys and any extra source keys.
func (c *Catalog) Coverage(extra ...string) []Coverage {
	keys := map[string]bool{}
	for _, b := range c.bundles {
		maps.Copy(keys, b.keys)
	}
	for _, k := range extra {
		keys[k] = true
	}
	var rows []Coverage
	for _, name := range slices.Sorted(maps.Keys(c.bundles)) {
		row := Coverage{Locale: name, Total: len(keys), Missing: []string{}}
		for k := range keys {
			if !c.bundles[name].keys[k] {
				row.Missing = append(row.Missing, k)
			}
		}
		slices.Sort(row.Missing)
		row.Translated = row.Total - len(row.Missing)
		rows = append(rows, row)
	}
	return rows
}

// Data supplies named template arguments. Plural sets Count and PluralCount.
type Data map[string]any

type requestKey struct{}
type request struct {
	catalog *Catalog
	locale  string
	chain   []string
}

func (c *Catalog) bind(locale string) request {
	r := request{catalog: c, locale: locale}
	for tag := language.Make(locale); tag != language.Und; tag = tag.Parent() {
		if name := tag.String(); c.bundles[name] != nil {
			r.chain = append(r.chain, name)
		}
	}
	for _, name := range c.fallback {
		if !slices.Contains(r.chain, name) {
			r.chain = append(r.chain, name)
		}
	}
	return r
}

func current(ctx context.Context) request { r, _ := ctx.Value(requestKey{}).(request); return r }

// Locale returns the negotiated language or the empty string outside middleware.
func Locale(ctx context.Context) string { return current(ctx).locale }

// ErrMissing indicates that a key was absent from the entire fallback chain.
var ErrMissing = errors.New("missing translation")

func (r request) lookup(keys []string, data Data, count any) (string, error) {
	if r.catalog == nil {
		return "", ErrMissing
	}
	for i, name := range r.chain {
		b := r.catalog.bundles[name]
		for _, key := range keys {
			if !b.keys[key] {
				continue
			}
			return b.local.Localize(&engine.LocalizeConfig{MessageID: key, TemplateData: data, PluralCount: count, TemplateParser: &tmpl.TextParser{Option: "missingkey=error"}})
		}
		if i == 0 && r.catalog.missing != nil {
			r.catalog.missing(r.locale, keys[0])
		}
	}
	return "", fmt.Errorf("%w: %s", ErrMissing, keys[0])
}

// Translate renders a key for a request or background task. A nil count disables plurals.
func Translate(ctx context.Context, key string, data Data, count *int) (string, error) {
	var n any
	if count != nil {
		n = *count
		d := Data{}
		maps.Copy(d, data)
		d["Count"] = n
		d["PluralCount"] = n
		data = d
	}
	return current(ctx).lookup([]string{key}, data, n)
}

func render(c *opengo.Context, key string, count *int, args []Data) string {
	var d Data
	if len(args) > 0 {
		d = args[0]
	}
	s, err := Translate(c.Context(), key, d, count)
	if err != nil {
		return key
	}
	return s
}

// T renders a message with an optional data map, returning the key on failure.
func T(c *opengo.Context, key string, args ...Data) string { return render(c, key, nil, args) }

// Plural selects a CLDR plural form for count.
func Plural(c *opengo.Context, key string, count int, args ...Data) string {
	return render(c, key, &count, args)
}
