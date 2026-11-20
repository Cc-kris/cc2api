package service

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResponsesStreamWriteBufferDiscardsUncommittedOutput(t *testing.T) {
	var downstream bytes.Buffer
	staged := newResponsesStreamWriteBuffer(&downstream, 128<<10)
	prefix := strings.Repeat("note\n", 16<<10)
	_, err := staged.WriteString(prefix)
	require.NoError(t, err)
	require.Empty(t, downstream.String())

	// A batch that does not fit must not release the staged prefix.
	_, err = staged.WriteString(prefix + prefix)
	require.ErrorIs(t, err, errResponsesStreamOutputBufferFull)
	require.ErrorIs(t, staged.Flush(), errResponsesStreamOutputBufferFull)
	require.Empty(t, downstream.String())

	staged.Reset()
	require.Zero(t, staged.buf.Cap(), "discarding also releases the large buffer")
	_, err = staged.WriteString("data: sample\n\n")
	require.NoError(t, err)
	require.NoError(t, staged.Flush())
	require.Equal(t, "data: sample\n\n", downstream.String())
}
