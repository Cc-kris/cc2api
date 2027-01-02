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

func TestResponsesStreamWriteBufferTruncatePreservesClosedPrefixAndClearsOverflow(t *testing.T) {
	var downstream bytes.Buffer
	staged := newResponsesStreamWriteBuffer(&downstream, 64)
	closedPrefix := "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n"
	_, err := staged.WriteString(closedPrefix)
	require.NoError(t, err)
	checkpointLen := staged.Buffered()

	_, err = staged.WriteString("event: response.completed\ndata: {\"type\":\"response.completed\"}\n")
	require.NoError(t, err)
	require.Greater(t, staged.Buffered(), checkpointLen)

	// Truncating beyond current length is a safe no-op.
	staged.Truncate(staged.Buffered() + 100)
	require.Greater(t, staged.Buffered(), checkpointLen)

	// Truncating back to the checkpoint discards only the unclosed suffix.
	staged.Truncate(checkpointLen)
	require.Equal(t, checkpointLen, staged.Buffered())
	require.NoError(t, staged.Flush())
	require.Equal(t, closedPrefix, downstream.String())

	// Overflow inside an unclosed event is cleared once truncated below limit.
	downstream.Reset()
	_, err = staged.WriteString(closedPrefix)
	require.NoError(t, err)
	checkpointLen = staged.Buffered()
	_, err = staged.WriteString(strings.Repeat("x", staged.limit))
	require.ErrorIs(t, err, errResponsesStreamOutputBufferFull)
	require.ErrorIs(t, staged.Flush(), errResponsesStreamOutputBufferFull)

	staged.Truncate(checkpointLen)
	require.Equal(t, checkpointLen, staged.Buffered())
	_, err = staged.WriteString("event: error\ndata: {\"type\":\"error\"}\n\n")
	require.NoError(t, err)
	require.NoError(t, staged.Flush())
	require.Equal(t, closedPrefix+"event: error\ndata: {\"type\":\"error\"}\n\n", downstream.String())

	// Truncate(<=0) resets and releases oversized buffers.
	_, err = staged.WriteString(strings.Repeat("a", responsesStreamWriteSlack+1))
	require.NoError(t, err)
	staged.Truncate(0)
	require.Zero(t, staged.Buffered())
	require.Zero(t, staged.buf.Cap())
}
