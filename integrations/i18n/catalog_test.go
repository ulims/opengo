package i18n

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/ulims/opengo"
)

func catalogs() fstest.MapFS {
	return fstest.MapFS{
		"locales/en.json": {Data: []byte(`{"hello":"Hello {{.Name}}","created":"Created","only":"English","cart":{"one":"One item","other":"{{.Count}} items"},"validation.required":"Required"}`)},
		"locales/fr.yaml": {Data: []byte(`created: Créé
hello: Bonjour {{.Name}}
error.ROUTE_NOT_FOUND: Introuvable
error.VALIDATION_FAILED: Invalide
validation.required: '{{.Field}} obligatoire'
validation.email.required: Adresse obligatoire
`)},
		"locales/fr-CA.toml": {Data: []byte(`regional = "Québec"`)},
		"locales/de.yml":     {Data: []byte("otherKey: Hallo\n")},
	}
}
func config() Config {
	return Config{FS: catalogs(), Directory: "locales", DefaultLocale: "en", Fallbacks: []string{"de"}}
}
func must(t testing.TB, cfg Config) *Catalog {
	t.Helper()
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNegotiation(t *testing.T) {
	c := must(t, config())
	for _, tc := range [][3]string{
		{"fr-CA", "de", "fr-CA"}, {"xx", "fr-FR", "fr"}, {"", "fr;q=0.3, de;q=0.9", "de"}, {"", "fr;q=0", "en"}, {"", "zh-CN", "en"}, {"", "%%", "en"}, {"", "", "en"}, {"", "*", "en"},
	} {
		if got := c.Resolve(tc[0], tc[1]); got != tc[2] {
			t.Errorf("%q got %q", tc, got)
		}
	}
}

func TestTranslationAndPropagation(t *testing.T) {
	cfg := config()
	var misses []string
	cfg.OnMissing = func(locale, key string) { misses = append(misses, locale+"/"+key) }
	c := must(t, cfg)
	ctx := c.WithLocale(t.Context(), "fr-CA")
	for _, tc := range [][2]string{{"regional", "Québec"}, {"hello", "Bonjour Ada"}, {"otherKey", "Hallo"}, {"only", "English"}} {
		s, err := Translate(ctx, tc[0], Data{"Name": "Ada"}, nil)
		if err != nil || s != tc[1] {
			t.Errorf("%q = %q %v", tc[0], s, err)
		}
	}
	if _, err := Translate(ctx, "absent", nil, nil); !errors.Is(err, ErrMissing) {
		t.Fatal(err)
	}
	if !slices.Equal(misses, []string{"fr-CA/hello", "fr-CA/otherKey", "fr-CA/only", "fr-CA/absent"}) {
		t.Fatal(misses)
	}
	if _, err := Translate(ctx, "hello", nil, nil); err == nil {
		t.Fatal("expected interpolation error")
	}
	data := Data{"Count": 100}
	for n, want := range map[int]string{0: "0 items", 1: "One item", 2: "2 items"} {
		s, err := Translate(ctx, "cart", data, &n)
		if err != nil || s != want || data["Count"] != 100 {
			t.Fatalf("%d: %s %v", n, s, err)
		}
	}
	h := http.Header{}
	Propagate(ctx, h)
	if h.Get("Accept-Language") != "fr-CA" || Locale(c.WithLocale(context.Background(), Metadata(ctx)["accept-language"])) != "fr-CA" {
		t.Fatal(h)
	}
	if len(Metadata(t.Context())) != 0 {
		t.Fatal("unexpected locale")
	}
	rows := c.Coverage("missing")
	if len(rows) != 4 || rows[0].Locale != "de" || rows[0].Translated != 1 || !slices.Contains(rows[0].Missing, "missing") {
		t.Fatalf("%+v", rows)
	}
}

func TestRenderer(t *testing.T) {
	cfg := config()
	cfg.Preferred = func(c *opengo.Context) string { return "fr-CA" }
	catalog := must(t, cfg)
	app := opengo.New(opengo.Config{Renderer: Renderer(nil)})
	app.Use(catalog.Middleware())
	e := opengo.ValidationFields("bad", opengo.FieldError{Field: "email", Code: "required", Message: "old"}, opengo.FieldError{Field: "name", Code: "required", Message: "old"})
	app.GET("/err", func(c *opengo.Context) error { return e })
	app.GET("/ok", func(c *opengo.Context) error {
		return c.Success(201, "created", []string{T(c, "hello", Data{"Name": "Ada"}), Plural(c, "cart", 2), T(c, "absent")})
	})
	for _, p := range []string{"/err", "/ok"} {
		r := httptest.NewRequest("GET", p, nil)
		r.Header.Set("Accept-Language", "de")
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		if w.Header().Get("Content-Language") != "fr-CA" || w.Header().Get("Vary") != "Accept-Language" || w.Header().Get("Cache-Control") != "private" {
			t.Fatal(w.Header())
		}
		var env opengo.APIResponse
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		if p == "/err" {
			if w.Code != 400 || env.Message != "Invalide" || env.ErrorCode == nil || *env.ErrorCode != "VALIDATION_FAILED" || len(env.Errors) != 2 || env.Errors[0].Message != "Adresse obligatoire" || env.Errors[1].Message != "name obligatoire" || env.Errors[1].Code != "required" {
				t.Fatal(w.Body.String())
			}
			if e.Message != "bad" || e.Fields[1].Message != "old" {
				t.Fatal("shared error modified")
			}
		} else if w.Code != 201 || env.Message != "Créé" || fmt.Sprint(env.Data) != "[Bonjour Ada 2 items absent]" {
			t.Fatal(w.Body.String())
		}
	}
}

func TestIsolation(t *testing.T) {
	c := must(t, config())
	a := opengo.New()
	a.Use(c.Middleware())
	a.GET("/", func(ctx *opengo.Context) error { return ctx.String(200, T(ctx, "created")) })
	var wg sync.WaitGroup
	for range 50 {
		for lang, want := range map[string]string{"en": "Created", "fr": "Créé"} {
			wg.Go(func() {
				r := httptest.NewRequest("GET", "/", nil)
				r.Header.Set("Accept-Language", lang)
				w := httptest.NewRecorder()
				a.ServeHTTP(w, r)
				if w.Body.String() != want {
					t.Errorf("%s got %s", lang, w.Body.String())
				}
			})
		}
	}
	wg.Wait()
}

func TestInvalid(t *testing.T) {
	for _, raw := range []string{"", "{", `{"broken":"{{.Foo"}`, `{"missing":{"one":"one"}}`, `{"empty":""}`} {
		_, err := New(Config{FS: fstest.MapFS{"en.json": {Data: []byte(raw)}}, DefaultLocale: "en"})
		if err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	cfg := config()
	cfg.Locales = []string{"fr", "en"}
	if _, err := New(cfg); err == nil {
		t.Fatal("unsupported fallback")
	}
	cfg.Fallbacks = nil
	if got := must(t, cfg).Resolve("", "de"); got != "en" {
		t.Fatal(got)
	}
}

func FuzzIntegration(f *testing.F) {
	c := must(f, config())
	f.Add("fr-CA", "en;q=0.5,fr")
	f.Add("", "%")
	f.Fuzz(func(t *testing.T, pref, header string) {
		if len(pref)+len(header) > 1024 {
			return
		}
		if c.bundles[c.Resolve(pref, header)] == nil {
			t.Fatal("unsupported negotiated locale")
		}
	})
}

func TestTransport(t *testing.T) {
	c := must(t, config())
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Seen", r.Header.Get("Accept-Language"))
	}))
	defer s.Close()
	client := http.Client{Transport: Transport{Base: s.Client().Transport}}
	for explicit, want := range map[string]string{"": "fr-CA", "en": "en"} {
		req, err := http.NewRequestWithContext(c.WithLocale(t.Context(), "fr-CA"), "GET", s.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		if explicit != "" {
			req.Header.Set("Accept-Language", explicit)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.Header.Get("Seen") != want || req.Header.Get("Accept-Language") != explicit {
			t.Fatal(resp.Header, req.Header)
		}
	}
}

func TestSupportedLanguages(t *testing.T) {
	files := fstest.MapFS{}
	for _, name := range []string{"en", "fr", "es", "ha", "yo", "ig", "ar"} {
		files[name+".json"] = &fstest.MapFile{Data: []byte(`{"cart":{"one":"single","two":"dual","few":"few","other":"many"}}`)}
	}
	c := must(t, Config{FS: files, DefaultLocale: "en"})
	for name := range c.bundles {
		n := 2
		got, err := Translate(c.WithLocale(t.Context(), name), "cart", nil, &n)
		if err != nil || got == "" || name == "ar" && got != "dual" {
			t.Fatalf("%s %s %v", name, got, err)
		}
	}
}
