//go:build integration

package order

import (
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/testint"
)

func TestCheckoutRiskConcurrentDatabases(t *testing.T) {
	t.Run("mysql", func(t *testing.T) { checkConcurrentOrderRisk(t, testint.MySQL(t).Data) })
	t.Run("postgres", func(t *testing.T) { checkConcurrentOrderRisk(t, testint.PG(t).Data) })
}
