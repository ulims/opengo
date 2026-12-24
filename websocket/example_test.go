package websocket_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"

	"github.com/ulims/opengo"
	"github.com/ulims/opengo/websocket"
)

func Example() {
	app := opengo.New()
	app.GET("/echo", websocket.Handler(websocket.Upgrader{}, func(c *opengo.Context, conn *websocket.Conn) {
		for {
			typ, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}
			_ = conn.WriteMessage(typ, append([]byte("echo: "), msg...))
		}
	}))
	srv := httptest.NewServer(app)
	defer srv.Close()

	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http")+"/echo", nil)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer conn.Close()
	_ = conn.WriteMessage(websocket.TextMessage, []byte("hello"))
	_, msg, _ := conn.ReadMessage()
	fmt.Println(string(msg))
	// Output: echo: hello
}
