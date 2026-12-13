package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/rand"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestClaudeRequestCompressionReportedRawSize(t *testing.T) {
	const reportedRawSize = 36_536_880
	for _, tc := range []struct {
		name, prefix, suffix string
		randomBase64         bool
	}{
		{
			name:   "compressible text beyond old decoded limit",
			prefix: `{"model":"claude-opus-5-5","messages":[{"role":"user","content":"`,
			suffix: `"}]}`,
		},
		{
			name:   "compressible tool output",
			prefix: `{"model":"claude-opus-5-5","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"fixture","content":"`,
			suffix: `"}]}]}`,
		},
		{
			name:         "high entropy attachment local fixture",
			prefix:       `{"model":"claude-opus-5-5","messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"`,
			suffix:       `"}}]}]}`,
			randomBase64: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := make([]byte, 0, reportedRawSize)
			body = append(body, tc.prefix...)
			remaining := reportedRawSize - len(tc.prefix) - len(tc.suffix)
			if tc.randomBase64 {
				random := make([]byte, remaining/4*3)
				_, err := rand.New(rand.NewSource(1072026)).Read(random)
				require.NoError(t, err)
				body = base64.StdEncoding.AppendEncode(body, random)
				decoded, err := base64.StdEncoding.DecodeString(string(body[len(tc.prefix):]))
				require.NoError(t, err)
				require.True(t, bytes.Equal(random, decoded), "attachment fixture must be valid base64")
			} else {
				body = append(body, strings.Repeat("normal log line\n", remaining/16)...)
				// Use JSON-safe padding; this fixture never reaches a network.
				body = bytes.ReplaceAll(body, []byte{'\n'}, []byte{' '})
			}
			body = append(body, tc.suffix...)
			body = append(body, bytes.Repeat([]byte{' '}, reportedRawSize-len(body))...)
			require.Len(t, body, reportedRawSize)
			require.True(t, json.Valid(body), "fixture must be valid JSON")
			for _, level := range []int{gzip.BestSpeed, gzip.HuffmanOnly} {
				var reference bytes.Buffer
				writer, err := gzip.NewWriterLevel(&reference, level)
				require.NoError(t, err)
				_, err = writer.Write(body)
				require.NoError(t, err)
				require.NoError(t, writer.Close())
				t.Logf("reference level=%d raw_bytes=%d compressed_bytes=%d", level, len(body), reference.Len())
				reader, err := gzip.NewReader(bytes.NewReader(reference.Bytes()))
				require.NoError(t, err)
				decoded, err := io.ReadAll(reader)
				require.NoError(t, err)
				require.NoError(t, reader.Close())
				require.True(t, bytes.Equal(body, decoded), "gzip round trip must be lossless")
			}
			req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, claudeAPIURL, bytes.NewReader(body))
			require.NoError(t, err)
			err = applyClaudeRequestCompression(nil, &Account{Platform: PlatformAnthropic, Type: AccountTypeOAuth}, req, body)
			require.NoError(t, err, "raw size above 31 MB is not the compressed wire-size criterion")
			require.Equal(t, "gzip", req.Header.Get("Content-Encoding"))
			require.LessOrEqual(t, req.ContentLength, int64(claudeRequestWireLimit))
			t.Logf("raw_bytes=%d compressed_bytes=%d", len(body), req.ContentLength)
			reader, err := gzip.NewReader(req.Body)
			require.NoError(t, err)
			decoded, err := io.ReadAll(reader)
			require.NoError(t, err)
			require.NoError(t, reader.Close())
			require.NoError(t, req.Body.Close())
			require.True(t, bytes.Equal(body, decoded), "the accepted compressed request must preserve every byte")
			replay, err := req.GetBody()
			require.NoError(t, err)
			replayBytes, err := io.ReadAll(replay)
			require.NoError(t, err)
			require.NoError(t, replay.Close())
			require.Equal(t, req.ContentLength, int64(len(replayBytes)))
		})
	}
}

func TestClaudeRequestCompressionEntropyFallback(t *testing.T) {
	random := make([]byte, 192*1024)
	_, err := rand.New(rand.NewSource(1072026)).Read(random)
	require.NoError(t, err)
	body := base64.StdEncoding.AppendEncode(nil, random)
	var reference bytes.Buffer
	writer, err := gzip.NewWriterLevel(&reference, gzip.HuffmanOnly)
	require.NoError(t, err)
	_, err = writer.Write(body)
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	wire, err := gzipClaudeRequestBody(context.Background(), body, reference.Len()+1024)
	require.NoError(t, err, "try the entropy encoding before declaring a compressible attachment too large")
	require.LessOrEqual(t, len(wire), reference.Len()+1024)
	reader, err := gzip.NewReader(bytes.NewReader(wire))
	require.NoError(t, err)
	decoded, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.NoError(t, reader.Close())
	require.Equal(t, body, decoded)
}

func TestClaudeRequestCompressionErrorReportsCompressedMeasurement(t *testing.T) {
	err := &ClaudeRequestSizeError{Kind: "wire_bytes", RawBytes: 36_536_880,
		WireBytesAtLeast: 31_000_001, LimitBytes: 31_000_000}
	message := err.Error()
	require.Contains(t, message, "31000001", "show the measured compressed-size lower bound, not just raw size")
	require.Contains(t, message, "36536880")
	require.Contains(t, message, "31000000")
	require.Contains(t, message, "at least")
	require.Contains(t, message, "exact compressed size was not measured")
	require.NotContains(t, message, "bytes before gzip and exceeds")
}
