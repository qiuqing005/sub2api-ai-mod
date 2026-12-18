package service

import "time"

// Track only preparation work. Late edits, a failed bind, and the encoder's
// window fallback must not be counted as successful zero-copy uploads.
type codexSegmentObservation struct {
	bucket  *codexMetricBucket
	result  codexOutcome
	reason  string
	elapsed time.Duration
}

func newCodexSegmentObservation(account *Account, size int, toolEnvelope, toolMemory bool) codexSegmentObservation {
	o := codexSegmentObservation{bucket: codexBucket(int64(size))}
	zipped := account.IsCodexRequestCompressionEnabled() && extensionEnabled(extCodexZstd)
	switch {
	case account.Type != AccountTypeOAuth:
		o.reason = "account"
	case (zipped && !extensionEnabled(extSegmentedZstd)) || (!zipped && !extensionEnabled(extSegmentedJSON)):
		o.result, o.reason = codexDisabled, "disabled"
	case size < segmentMinBytes || (zipped && size < segmentZstdWindow):
		o.reason = "below_threshold"
	case toolEnvelope && !toolMemory && !extensionEnabled(extToolMemory):
		o.result, o.reason = codexDisabled, "tools_disabled"
	case !segmentCodecAvailable:
		o.result, o.reason = codexFallback, "codec_unavailable"
	default:
		o.reason = "shape"
	}
	return o
}

func (o *codexSegmentObservation) finish(s *segmentedOpenAIBody) {
	if o.bucket == nil {
		return
	}
	var input, saved int64
	if s != nil {
		switch {
		case s.encodeFallback && s.size() <= segmentZstdWindow:
			o.result, o.reason = codexFallback, "zstd_window"
		case s.encodeFallback:
			o.result, o.reason = codexFailure, "zstd_encode"
		default:
			input = s.size()
			saved = input - int64(s.owned)
			o.result, o.reason = codexHit, ""
		}
	}
	o.bucket.record(&o.bucket.Segment, o.result, o.reason, o.elapsed, input, saved)
	o.bucket = nil
}
