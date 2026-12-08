package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// 鉴权头由 RoundTripper 注入，且不修改调用方传入的请求。
func TestBearerTransportAddsAuthorizationHeader(t *testing.T) {
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
	}))
	defer srv.Close()

	req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := (&http.Client{Transport: bearerTransport{token: "s3cret"}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()

	if got.Get("Authorization") != "Bearer s3cret" {
		t.Errorf("服务端收到的 Authorization = %q, want Bearer s3cret", got.Get("Authorization"))
	}
	if req.Header.Get("Authorization") != "" {
		t.Errorf("调用方的原始请求被修改: Authorization = %q", req.Header.Get("Authorization"))
	}
}
