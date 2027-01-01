package eduba

import (
	"testing"
	"time"

	"github.com/ipfs/go-cid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCounter(t *testing.T) {
	api := newAPI(t)
	c, err := newCounter(api)
	require.NoError(t, err)
	folder := addTree(t, api, map[string]string{"1.pdf": "one", "deep/2.pdf": "two", "deep/er/3.pdf": "three", "copy.pdf": "one"})
	assert.Equal(t, 3, c.files(t.Context(), folder))
	assert.Equal(t, 1, c.files(t.Context(), addFileFor(t, api, "single")))

	missing := cid.MustParse(missingCid)
	assert.Zero(t, c.files(t.Context(), missing))
	require.Equal(t, missing, addFileFor(t, api, "hello world"))
	assert.Zero(t, c.files(t.Context(), missing), "it is not looked for all the time")
	c.counts[missing] = count{at: time.Now().Add(-rereadInterval)}
	assert.Equal(t, 1, c.files(t.Context(), missing))
}
