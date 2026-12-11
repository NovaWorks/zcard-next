//go:build integration

package catalog

import (
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/testint"
)

func TestProductNameSearchSQLDialects(t *testing.T) {
	t.Run("mysql", func(t *testing.T) {
		checkProductNameSearch(t, testint.MySQL(t).Data)
	})
	t.Run("postgres", func(t *testing.T) {
		checkProductNameSearch(t, testint.PG(t).Data)
	})
}
