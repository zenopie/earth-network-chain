package keeper

import (
	"strings"

	"github.com/earth-network/earth/x/allocation/types"
)

// resolveOptionTitleAndDescription returns the canonical (title, description) pair to store.
// When a caller provides an explicit title, both fields are stored verbatim.
// When a client omits title and packs "Title — Description" into description,
// we split it cleanly so on-chain state carries structured title + description either way.
func resolveOptionTitleAndDescription(title, description string) (string, string) {
	if title != "" {
		return title, description
	}
	if parsedTitle, parsedDesc, ok := splitLegacyTitleAndDescription(description); ok && len(parsedTitle) <= types.MaxTitleLen {
		return parsedTitle, parsedDesc
	}
	return "", description
}

func splitLegacyTitleAndDescription(raw string) (title, detail string, ok bool) {
	if idx := strings.IndexByte(raw, '\n'); idx > 0 {
		left := strings.TrimSpace(raw[:idx])
		right := strings.TrimSpace(raw[idx+1:])
		if left != "" && right != "" && len(left) <= types.MaxTitleLen {
			return left, right, true
		}
	}
	for _, sep := range []string{" — ", " – ", " - ", ": ", " · "} {
		if idx := strings.Index(raw, sep); idx > 0 {
			left := strings.TrimSpace(raw[:idx])
			right := strings.TrimSpace(raw[idx+len(sep):])
			if left != "" && right != "" && len(left) <= types.MaxTitleLen {
				return left, right, true
			}
		}
	}
	return "", "", false
}
