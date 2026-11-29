//go:build !fullstack

package web

import (
	"context"
	"net/http"
)

func NewSocialPageHandler(next http.Handler, _ func(context.Context, string) (bool, error)) http.Handler {
	return next
}
