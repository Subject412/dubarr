package transcode

import (
	"fmt"
	"strings"
)

// Reference compression policy (ADR-0031, #327). A reference-only vault track
// is encoded once, at ingest, to a fixed target: a per-track bitrate search was
// rejected, so the only question the guard answers is whether that fixed target
// is worth the loss.
const (
	// ReferenceBitrateBPS is the fixed Opus target for reference tracks.
	ReferenceBitrateBPS = 96_000
	// MinSavingFraction is the relative floor a compression must clear.
	MinSavingFraction = 0.05
	// MinSavingBytes is the absolute floor a compression must clear. Both
	// floors must be met: a 1% saving on a huge file is still churn on the
	// vault's write-once bytes.
	MinSavingBytes = 256 << 10
)

// Reason codes reported with a verdict. The extract worker logs them and the
// archived-compression preview surfaces them, so one vocabulary serves both.
const (
	reasonAlreadyOpus     = "already_opus"
	reasonUnknownDuration = "unknown_duration"
	reasonUnknownSize     = "unknown_size"
	reasonWouldGrow       = "would_grow"
	reasonSavingTooSmall  = "saving_too_small"
	reasonWorthwhile      = "worthwhile"
)

// CompressionEstimate is the judgement on one track: whether the fixed target
// is expected to save enough to be worth the encode, the numbers behind it, and
// a human reason. SavingBytes is negative when the estimate would grow the
// file.
type CompressionEstimate struct {
	Applicable     bool
	ReasonCode     string
	Reason         string
	EstimatedBytes int64
	SavingBytes    int64
	SavingPct      float64
}

// ReferenceCompressionVerdict judges a track against the fixed reference
// target. It is pure: the caller supplies the probed codec/bitrate/duration and
// the file's own size. A track is only applicable when the estimate saves at
// least both MinSavingFraction and MinSavingBytes; the post-encode actual is
// still checked separately by [ReferenceSavingWorthwhile], because the estimate
// ignores container overhead.
func ReferenceCompressionVerdict(codec string, bitrateBPS int, durationMS int64, sizeBytes int64, channels int) CompressionEstimate {
	if strings.EqualFold(codec, CodecOpus) {
		return CompressionEstimate{
			ReasonCode: reasonAlreadyOpus,
			Reason:     "already Opus; no encode is needed",
		}
	}
	if durationMS <= 0 {
		return CompressionEstimate{
			ReasonCode: reasonUnknownDuration,
			Reason:     "the duration is unknown, so the encoded size cannot be predicted",
		}
	}
	if sizeBytes <= 0 {
		return CompressionEstimate{
			ReasonCode: reasonUnknownSize,
			Reason:     "the file size is unknown, so the saving cannot be predicted",
		}
	}

	// 96 kbps is 12 000 bytes per second; the millisecond duration keeps the
	// number integral for any track length.
	estimated := int64(ReferenceBitrateBPS) * durationMS / (8 * 1000)
	est := CompressionEstimate{
		EstimatedBytes: estimated,
		SavingBytes:    sizeBytes - estimated,
		SavingPct:      100 * float64(sizeBytes-estimated) / float64(sizeBytes),
	}
	change := ChannelChange(channels)
	if est.SavingBytes <= 0 {
		return CompressionEstimate{
			EstimatedBytes: est.EstimatedBytes,
			SavingBytes:    est.SavingBytes,
			SavingPct:      est.SavingPct,
			ReasonCode:     reasonWouldGrow,
			Reason: fmt.Sprintf("the %d bps estimate (%d bytes) is not smaller than the %d-byte (%d bps) file; %s",
				ReferenceBitrateBPS, estimated, sizeBytes, bitrateBPS, change),
		}
	}
	if !ReferenceSavingWorthwhile(sizeBytes, estimated) {
		return CompressionEstimate{
			EstimatedBytes: est.EstimatedBytes,
			SavingBytes:    est.SavingBytes,
			SavingPct:      est.SavingPct,
			ReasonCode:     reasonSavingTooSmall,
			Reason: fmt.Sprintf("saving %d bytes (%.1f%%) does not reach both %d bytes and %.0f%%; %s",
				est.SavingBytes, est.SavingPct, MinSavingBytes, MinSavingFraction*100, change),
		}
	}
	return CompressionEstimate{
		Applicable:     true,
		EstimatedBytes: est.EstimatedBytes,
		SavingBytes:    est.SavingBytes,
		SavingPct:      est.SavingPct,
		ReasonCode:     reasonWorthwhile,
		Reason: fmt.Sprintf("saving %d bytes (%.1f%%) at %d bps; %s",
			est.SavingBytes, est.SavingPct, ReferenceBitrateBPS, change),
	}
}

// ReferenceSavingWorthwhile reports whether an encode is worth publishing. The
// same threshold judges both decisions: [ReferenceCompressionVerdict] applies it
// to the pre-encode estimate and this function applies it to the measured byte
// counts after the encode, so a previewed candidate that did not deliver is
// discarded rather than archived.
func ReferenceSavingWorthwhile(oldBytes, newBytes int64) bool {
	if oldBytes <= 0 || newBytes <= 0 || newBytes >= oldBytes {
		return false
	}
	saving := oldBytes - newBytes
	return saving >= MinSavingBytes && atLeastFraction(saving, oldBytes, MinSavingFraction)
}

// atLeastFraction reports whether saving is at least fraction of size. It is
// the only place MinSavingFraction becomes a comparison, so the constant and
// the guard cannot drift apart.
func atLeastFraction(saving, size int64, fraction float64) bool {
	if size <= 0 {
		return false
	}
	return float64(saving)/float64(size) >= fraction
}

// ChannelChange states what the fixed stereo target does to the source layout,
// so a skip reason or preview row never hides a downmix. The archived-compression
// preview shows it per row; keeping it here means the preview and the ingest
// message cannot describe the same downmix differently.
func ChannelChange(channels int) string {
	switch channels {
	case 0:
		return "unknown channels → stereo"
	case 1:
		return "mono → stereo"
	case 2:
		return "stereo (unchanged)"
	case 6:
		return "5.1 → stereo"
	case 8:
		return "7.1 → stereo"
	default:
		return fmt.Sprintf("%d channels → stereo", channels)
	}
}
