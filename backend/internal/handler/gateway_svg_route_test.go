//go:build unit

package handler

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRebuildGatewaySVGBody_BitmapNegationAndIntent(t *testing.T) {
	makeReq := func(content string) []byte {
		raw, err := json.Marshal(map[string]any{
			"model":      "claude-sonnet-4-5",
			"max_tokens": 1024,
			"stream":     true,
			"messages": []map[string]any{
				{"role": "user", "content": content},
			},
		})
		require.NoError(t, err)
		return raw
	}

	for _, tc := range []struct {
		name    string
		content string
		wantSVG bool
	}{
		{name: "zh_svg_not_png", content: "生成 SVG 图标，不要 PNG", wantSVG: true},
		{name: "zh_svg_not_png_or_jpg", content: "请绘制一个 SVG 图标，不要 PNG 或 JPG", wantSVG: true},
		{name: "zh_svg_not_bitmap", content: "生成 SVG 图标，不是位图", wantSVG: true},
		{name: "zh_svg_no_export_png", content: "制作一个 SVG 徽章，不要导出 PNG", wantSVG: true},
		{name: "en_svg_not_png", content: "Create a standalone SVG icon of a circle, not PNG.", wantSVG: true},
		{name: "en_svg_without_png_or_webp", content: "Generate an SVG badge without PNG or WebP.", wantSVG: true},
		{name: "en_svg_instead_of_png", content: "Draw an SVG logo instead of a PNG.", wantSVG: true},
		{name: "zh_png_only", content: "只生成 PNG", wantSVG: false},
		{name: "zh_svg_and_png", content: "生成 SVG 图标并导出 PNG", wantSVG: false},
		{name: "zh_svg_not_png_but_jpg", content: "生成 SVG 图标，不要 PNG，但要 JPG", wantSVG: false},
		{name: "zh_not_svg_only_png", content: "不要生成 SVG，只生成 PNG", wantSVG: false},
		{name: "en_png_only", content: "Generate a PNG icon only.", wantSVG: false},
		{name: "en_svg_and_png", content: "Create an SVG icon and save as PNG.", wantSVG: false},
		{name: "en_convert_svg_to_png", content: "Convert this SVG to PNG.", wantSVG: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := rebuildGatewaySVGBody(makeReq(tc.content), "claude-sonnet-4-5")
			if tc.wantSVG {
				require.NotNil(t, got, "expected SVG specialty route for %q", tc.content)
			} else {
				require.Nil(t, got, "expected ordinary route for %q", tc.content)
			}
		})
	}
}

func TestValidateSVGArtifactOutput(t *testing.T) {
	const validSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><circle cx="12" cy="12" r="10"/></svg>`

	for _, tc := range []struct {
		name       string
		text       string
		stopReason string
		want       bool
	}{
		{name: "valid_standalone_end_turn", text: validSVG, stopReason: "end_turn", want: true},
		{name: "valid_fenced_stop_sequence", text: "```svg\n" + validSVG + "\n```", stopReason: "stop_sequence", want: true},
		{name: "truncated_max_tokens_stop_reason", text: validSVG, stopReason: "max_tokens", want: false},
		{name: "refusal_stop_reason", text: validSVG, stopReason: "refusal", want: false},
		{name: "empty_stop_reason", text: validSVG, stopReason: "", want: false},
		{name: "plain_prose_without_svg", text: "Here is an explanation of SVG icons.", stopReason: "end_turn", want: false},
		{name: "truncated_unclosed_svg", text: `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><circle cx="12"`, stopReason: "end_turn", want: false},
		{name: "trailing_truncated_second_svg", text: validSVG + "\n<svg><rect", stopReason: "end_turn", want: false},
		{name: "malformed_mismatched_xml", text: `<svg viewBox="0 0 24 24"><circle cx="12"></rect></svg>`, stopReason: "end_turn", want: false},
		{name: "noncompliant_script_element", text: `<svg viewBox="0 0 24 24"><script>alert(1)</script><circle cx="12" cy="12" r="10"/></svg>`, stopReason: "end_turn", want: false},
		{name: "noncompliant_onload_attr", text: `<svg onload="alert(1)" viewBox="0 0 24 24"><circle cx="12" cy="12" r="10"/></svg>`, stopReason: "end_turn", want: false},
		{name: "noncompliant_external_href", text: `<svg viewBox="0 0 24 24"><image href="https://evil.example/a.png"/></svg>`, stopReason: "end_turn", want: false},
		{name: "noncompliant_foreign_object", text: `<svg viewBox="0 0 24 24"><foreignObject><div>x</div></foreignObject></svg>`, stopReason: "end_turn", want: false},
		{name: "noncompliant_doctype", text: `<svg viewBox="0 0 24 24"><!DOCTYPE svg><circle cx="12" cy="12" r="10"/></svg>`, stopReason: "end_turn", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, validateSVGArtifactOutput(tc.text, tc.stopReason))
		})
	}
}
