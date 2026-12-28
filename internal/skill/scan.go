package skill

import (
	"regexp"
	"unicode"
)

type RiskWarning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

var (
	pipeToShellPattern = regexp.MustCompile(`(?i)\b(?:curl|wget)\b[^\n|]*\|[^\n]*\b(?:sh|bash|zsh)\b`)
	largeBase64Pattern = regexp.MustCompile(`[A-Za-z0-9+/]{256,}={0,2}`)
)

// ScanRisk returns non-blocking safety hints for suspicious skill instructions.
func ScanRisk(content string) []RiskWarning {
	var warnings []RiskWarning
	if pipeToShellPattern.MatchString(content) {
		warnings = append(warnings, RiskWarning{
			Code:    "pipe-to-shell",
			Message: "Contains a curl/wget pipe directly into a shell command.",
		})
	}
	if largeBase64Pattern.MatchString(content) {
		warnings = append(warnings, RiskWarning{
			Code:    "large-base64",
			Message: "Contains a long base64-encoded blob (>= 256 characters).",
		})
	}
	for _, r := range content {
		if isInvisibleOrBidi(r) {
			warnings = append(warnings, RiskWarning{
				Code:    "invisible-unicode",
				Message: "Contains invisible or bidirectional control Unicode characters.",
			})
			break
		}
	}
	return warnings
}

func isInvisibleOrBidi(r rune) bool {
	switch {
	case r >= 0x200B && r <= 0x200F:
		return true
	case r >= 0x202A && r <= 0x202E:
		return true
	case r == 0x2060:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	case r == 0xFEFF:
		return true
	case unicode.In(r, unicode.Cf) && r != 0x00AD:
		return true
	default:
		return false
	}
}
