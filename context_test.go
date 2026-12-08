package dbtx_test

import (
	"context"
	"testing"

	"github.com/alextanhongpin/dbtx"
	"github.com/alextanhongpin/dbtx/testing/dbtest"
	"github.com/stretchr/testify/assert"
)

func TestContextNamed(t *testing.T) {
	a := dbtx.NewNamed("a", dbtest.DB(t))
	b := dbtx.NewNamed("b", dbtest.DB(t))

	is := assert.New(t)

	err := a.RunInTx(t.Context(), func(aCtx context.Context) error {
		b.RunInTx(aCtx, func(bCtx context.Context) error {
			is.True(dbtx.IsNamedTx(bCtx, "a"))
			is.True(dbtx.IsNamedTx(bCtx, "b"))
			return nil
		})

		is.True(dbtx.IsNamedTx(aCtx, "a"))
		is.False(dbtx.IsNamedTx(aCtx, "b"))
		return nil
	})
	is.NoError(err)
}
