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

func TestResponsesStreamWriteBufferBoundaryIsExactAndOverflowIsSticky(t *testing.T) {
	var downstream bytes.Buffer
	staged := newResponsesStreamWriteBuffer(&downstream, 0)
	require.Equal(t, responsesStreamWriteSlack, staged.limit)

	// A batch of exactly the remaining capacity is accepted.
	exact := strings.Repeat("x", staged.limit)
	_, err := staged.WriteString(exact)
	require.NoError(t, err)
	require.Equal(t, staged.limit, staged.Buffered())

	// One more byte overflows, and every later write or flush keeps the error.
	require.ErrorIs(t, staged.WriteByte('y'), errResponsesStreamOutputBufferFull)
	_, err = staged.Write([]byte("z"))
	require.ErrorIs(t, err, errResponsesStreamOutputBufferFull)
	require.ErrorIs(t, staged.Flush(), errResponsesStreamOutputBufferFull)
	require.Empty(t, downstream.String())

	// Reset clears the error. An empty flush then writes nothing downstream.
	staged.Reset()
	require.NoError(t, staged.Flush())
	require.Empty(t, downstream.String())
}
