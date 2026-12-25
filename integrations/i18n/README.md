# Localization for OpenGo

This optional module targets the OpenGo v1.1.0 release and works with core v1.0.0
or later. Only the integration imports go-i18n, x/text and the YAML and TOML
decoders. The core module remains standard-library-only.

## Try the local example

From this directory, run the [sample server](examples/store/main.go) and send a
request from another terminal.

```sh
go run ./examples/store
```

```sh
curl http://127.0.0.1:8080/orders \
  -H 'Content-Type: application/json' -H 'Accept-Language: fr-CA, en;q=0.6' \
  -d '{"name":"Ada","items":["tea","rice"]}'
```

The response has status 201, a French message and a summary of `2 articles`.
Send `{}` to see localized validation errors. The example embeds
[English JSON](examples/store/locales/en.json) and [French YAML](examples/store/locales/fr.yaml).

After the integration tag is published, install the library and CLI with

```sh
go get github.com/ulims/opengo/integrations/i18n@v1.1.0
go install github.com/ulims/opengo/integrations/i18n/cmd/opengo-i18n@v1.1.0
```

## Configure a service

```go
catalog, err := i18n.New(i18n.Config{
    Directory: "locales",
    DefaultLocale: "en",
    Locales: []string{"en", "fr", "fr-CA", "es", "ha", "yo", "ig"},
    Preferred: func(c *opengo.Context) string {
        // Authentication can place the user's stored preference in the request context.
        locale, _ := c.Context().Value(profileLanguageKey{}).(string)
        return locale
    },
    OnMissing: func(locale, key string) {
        log.Printf("missing translation locale=%q key=%q", locale, key)
    },
})
if err != nil {
    return err
}
app := opengo.New(opengo.Config{Renderer: i18n.Renderer(nil)})
// Register authentication before the locale middleware when using a profile.
app.Use(catalog.Middleware())
app.GET("/cart", func(c *opengo.Context) error {
    return c.Success(http.StatusOK, "cart.ready", map[string]string{
        "greeting": i18n.T(c, "hello", i18n.Data{"Name": "Ada"}),
        "summary": i18n.Plural(c, "items", 2),
    })
})
```

Use an application-defined context key for `profileLanguageKey` or omit
`Preferred`. Configure one file per locale in a dedicated directory. Omitting
`Locales` discovers all supported files. For embedded files, set `FS` to your
`embed.FS` and `Directory` to its subdirectory. Use trusted, developer-maintained
templates. Initialization rejects invalid language tags, missing configured
catalogs, empty translations and malformed templates. Callbacks can run
concurrently. Avoid logging raw message text if it may include personal data.

A supported user preference wins over weighted `Accept-Language`. The default
handles absent or unusable preferences. Responses set `Content-Language`
and `Vary: Accept-Language`. A nonempty profile preference also sets
`Cache-Control: private`. Avoid overriding these headers in other middleware.

For each key, lookup tries the selected locale, its supported CLDR parents,
the `Fallbacks` slice in order, then `DefaultLocale`. A miss in the selected
locale invokes `OnMissing` even if a fallback supplies a value. The language
header describes the negotiated response language. Individual messages
may use fallbacks. `T` and `Plural` return the key on failure. For explicit
errors use `Translate(ctx, key, data, count)` and `errors.Is(err, i18n.ErrMissing)`.
Pass a nil count for ordinary templates or a pointer to an integer for plurals.

### Catalog format

Use `en.json`, `fr.yaml`, `de.yml` or `fr-CA.toml`. Nested messages use dotted
IDs. For example, this TOML file provides a message and plural forms.

```toml
"cart.ready" = "Panier prêt"
hello = "Bonjour, {{.Name}} !"

[items]
one = "Un article"
other = "{{.Count}} articles"
```

Plural selection uses the language of the matching catalog. Supported forms
are `zero`, `one`, `two`, `few`, `many` and `other`. Missing forms use the required
`other` value. The module supplies both `Count` and `PluralCount`. Data uses Go
text templates. Render HTML with an appropriate escaping layer.

### Automatic envelope translation

Use `Renderer(nil)` for the standard envelope or wrap another `opengo.Renderer`.
The middleware alone provides request translations without changing rendering.

| Source | Lookup order in each locale |
|---|---|
| `Success`, `SuccessMeta`, `OK`, `Created` and other envelope helpers | Message argument or OpenGo's default message, such as `Request Successful` |
| Framework or application error | `error.<CODE>`, then the public message |
| Field error | `validation.<field>.<code>`, `validation.<code>`, then the field message |

A field template can use `{{.Field}}` and `{{.Code}}`. Automatic translation
preserves untranslated messages, status, error codes, data and metadata.
Custom renderers decide which values to display. Raw `c.JSON` responses
and custom error handlers that bypass the renderer need explicit helpers.
Avoid passing already translated strings to the automatic renderer.

## Pass the locale to another service

Use the incoming request context when creating outbound requests. An HTTP
client with `Transport: i18n.Transport{Base: existingTransport}` injects the
selected language unless the request already specifies one. For explicit
control, call `i18n.Propagate(ctx, req.Header)` on an initialized header map.

`i18n.Metadata(ctx)` returns a fresh string map for event headers or RPC
metadata. For gRPC, pass the selected language through the metadata API in
your service. The module has no gRPC dependency.

```go
// Sender
if lang := i18n.Locale(ctx); lang != "" {
    ctx = metadata.AppendToOutgoingContext(ctx, "accept-language", lang)
}
// Receiver
if values := metadata.ValueFromIncomingContext(ctx, "accept-language"); len(values) > 0 {
    ctx = catalog.WithLocale(ctx, values[0])
}
```

For queued work use `ctx = catalog.WithLocale(ctx, headers["accept-language"])`
and `i18n.Translate`. Store the language in each message. Do not retain pooled
OpenGo contexts after a request completes.

## Extract and check translations

Run from this module. Redirect the first command to a separate draft file
to avoid overwriting existing translations.

```sh
go run ./cmd/opengo-i18n ./examples/store
go run ./cmd/opengo-i18n -check -dir examples/store/locales -default en ./examples/store
```

The extractor parses Go source, including aliased imports, and emits sorted
JSON keys with empty placeholders. It reads literal IDs in `T`, `Plural`,
`Translate`, `Success` and `SuccessMeta`, literal OpenGo `NewError` codes and
`validate` tags. This is a syntax scan. Computed IDs, constants, custom
wrappers and dot imports need manual review. It skips tests, hidden
directories and vendor trees. Unrelated methods with the same success
helper names may also match.

The check exits nonzero for invalid catalogs or missing keys. Coverage
compares each locale with the union of source and catalog IDs, without
fallback credit. Intentional regional overrides can have incomplete direct
coverage. `catalog.Coverage("extra.dynamic.key")` supports custom CI policies.
Coverage checks IDs, not linguistic quality or every plural form.
