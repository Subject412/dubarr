package transcode

import (
	"strings"
	"testing"
)

// TestReferenceCompressionVerdict pins the ingest size guard (#327): a
// reference is only worth encoding when the fixed 96 kbps target is expected to
// save at least both 5% and 256 KiB. The table covers every skip reason the
// same verdict reports to the archived-compression preview.
func TestReferenceCompressionVerdict(t *testing.T) {
	const hourMS = int64(3_600_000)
	tests := []struct {
		name             string
		codec            string
		bitrateBPS       int
		durationMS       int64
		sizeBytes        int64
		channels         int
		applicable       bool
		reasonCode       string
		wantEstimated    int64
		wantSaving       int64
		wantReasonPhrase string
	}{
		{
			name:       "already opus is never re-encoded",
			codec:      "opus",
			bitrateBPS: 320_000,
			durationMS: hourMS,
			sizeBytes:  144_000_000,
			channels:   2,
			reasonCode: reasonAlreadyOpus,
		},
		{
			name:       "aac 64 kbps would grow",
			codec:      "aac",
			bitrateBPS: 64_000,
			durationMS: hourMS,
			sizeBytes:  28_800_000,
			channels:   2,
			reasonCode: reasonWouldGrow,
			// 96 kbps * 3600 s / 8 = 43.2 MB against a 28.8 MB source.
			wantEstimated: 43_200_000,
			wantSaving:    -14_400_000,
		},
		{
			name:          "5.1 ac3 is worth it",
			codec:         "ac3",
			bitrateBPS:    640_000,
			durationMS:    hourMS,
			sizeBytes:     288_000_000,
			channels:      6,
			applicable:    true,
			reasonCode:    reasonWorthwhile,
			wantEstimated: 43_200_000,
			wantSaving:    244_800_000,
		},
		{
			name:       "unknown duration",
			codec:      "aac",
			bitrateBPS: 128_000,
			durationMS: 0,
			sizeBytes:  10_000_000,
			channels:   2,
			reasonCode: reasonUnknownDuration,
		},
		{
			name:       "unknown size",
			codec:      "aac",
			bitrateBPS: 128_000,
			durationMS: hourMS,
			sizeBytes:  0,
			channels:   2,
			reasonCode: reasonUnknownSize,
		},
		{
			name:          "marginal saving below five percent",
			codec:         "ac3",
			bitrateBPS:    100_000,
			durationMS:    1_000_000,
			sizeBytes:     12_618_296,
			channels:      2,
			reasonCode:    reasonSavingTooSmall,
			wantEstimated: 12_000_000,
			wantSaving:    618_296,
		},
		{
			name:             "mono to stereo is named in the reason",
			codec:            "aac",
			bitrateBPS:       48_000,
			durationMS:       hourMS,
			sizeBytes:        21_600_000,
			channels:         1,
			reasonCode:       reasonWouldGrow,
			wantEstimated:    43_200_000,
			wantSaving:       -21_600_000,
			wantReasonPhrase: "mono → stereo",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ReferenceCompressionVerdict(tt.codec, tt.bitrateBPS, tt.durationMS, tt.sizeBytes, tt.channels)
			if got.Applicable != tt.applicable {
				t.Errorf("Applicable = %v, want %v (reason %q)", got.Applicable, tt.applicable, got.Reason)
			}
			if got.ReasonCode != tt.reasonCode {
				t.Errorf("ReasonCode = %q, want %q", got.ReasonCode, tt.reasonCode)
			}
			if got.Reason == "" {
				t.Error("Reason is empty; every verdict must explain itself")
			}
			if got.EstimatedBytes != tt.wantEstimated {
				t.Errorf("EstimatedBytes = %d, want %d", got.EstimatedBytes, tt.wantEstimated)
			}
			if got.SavingBytes != tt.wantSaving {
				t.Errorf("SavingBytes = %d, want %d", got.SavingBytes, tt.wantSaving)
			}
			if tt.wantReasonPhrase != "" && !strings.Contains(got.Reason, tt.wantReasonPhrase) {
				t.Errorf("Reason = %q, want it to name %q", got.Reason, tt.wantReasonPhrase)
			}
		})
	}
}

// TestReferenceSavingWorthwhile pins the post-encode half of the guard: the
// measured temp must beat the lossless file by at least both floors. The
// boundary pair is exact by construction — 256 KiB is exactly 5% of 5 MiB.
func TestReferenceSavingWorthwhile(t *testing.T) {
	const old = int64(5 << 20) // 5 MiB; 5% is exactly 256 KiB.
	tests := []struct {
		name     string
		oldBytes int64
		newBytes int64
		want     bool
	}{
		{name: "exactly both floors", oldBytes: old, newBytes: old - MinSavingBytes, want: true},
		{name: "one byte under the byte floor", oldBytes: old, newBytes: old - MinSavingBytes + 1, want: false},
		{name: "one byte better than both floors", oldBytes: old, newBytes: old - MinSavingBytes - 1, want: true},
		{name: "no saving", oldBytes: old, newBytes: old, want: false},
		{name: "the encode grew", oldBytes: old, newBytes: old + 1, want: false},
		{name: "under five percent", oldBytes: 6_000_000, newBytes: 5_700_600, want: false},
		{name: "above both floors", oldBytes: 6_000_000, newBytes: 5_700_000, want: true},
		{name: "zero old size", oldBytes: 0, newBytes: 0, want: false},
		{name: "zero new size", oldBytes: old, newBytes: 0, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ReferenceSavingWorthwhile(tt.oldBytes, tt.newBytes); got != tt.want {
				t.Errorf("ReferenceSavingWorthwhile(%d, %d) = %v, want %v", tt.oldBytes, tt.newBytes, got, tt.want)
			}
		})
	}
}
