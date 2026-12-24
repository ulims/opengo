# go-playground validator for opengo

This module adapts [go-playground/validator](https://github.com/go-playground/validator)
to opengo's field error format. Its dependencies are local to this module.

```go
import (
    "github.com/ulims/opengo"
    "github.com/ulims/opengo/integrations/playground"
)

app := opengo.New(opengo.Config{Validator: playground.New("binding")})
```

Use `playground.New("binding")` for DTOs that already carry Gin validation
tags, or `playground.New("validate")` to use go-playground rules in
`validate` tags. These run with go-playground's rule syntax and zero-value
semantics. Register custom rules with `Engine()` before serving requests.
OpenAPI infers its built-in constraints from `validate` tags. Use route
documentation for application-specific rules and rules expressed only in
`binding` tags.

To test this integration from the opengo checkout, run
`go test ./...` from `integrations/playground`.
