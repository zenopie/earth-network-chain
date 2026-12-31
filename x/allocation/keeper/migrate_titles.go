package keeper

import (
	"context"
	"strings"
	"unicode/utf8"

	"cosmossdk.io/collections"

	"github.com/earth-network/earth/x/allocation/types"
)

// resolveOptionTitleAndDescription returns the canonical (title, description) pair to store.
// When a caller provides an explicit title, both fields are stored verbatim.
// When a pre-v3.1.0 client omits title and packs "Title — Description" into description,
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

func truncateUTF8Bytes(s string, maxBytes int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxBytes {
		return s
	}
	cut := 0
	for i, r := range s {
		next := i + utf8.RuneLen(r)
		if next > maxBytes {
			break
		}
		cut = next
	}
	return strings.TrimSpace(s[:cut])
}

// MigrateOptionTitles backfills structured Title + Description on every existing
// allocation option across both streams during the v3.1.0 chain upgrade.
//
// It only mutates Title and Description (never AmountAllocated or Accumulated),
// so all weight and solvency invariants remain untouched.
func (k Keeper) MigrateOptionTitles(ctx context.Context) error {
	for _, stream := range types.Streams {
		var toUpdate []types.AllocationOption
		err := k.Options.Walk(ctx, collections.NewPrefixedPairRange[uint32, uint64](key(stream)), func(_ collections.Pair[uint32, uint64], opt types.AllocationOption) (bool, error) {
			if opt.Title != "" {
				return false, nil
			}
			switch opt.Handler {
			case types.HandlerRegistrationRewards:
				opt.Title = "Registration rewards"
				opt.Description = "Funds one-time welcome rewards paid to new verified humans upon passport registration."
			case types.HandlerLPRewards:
				opt.Title = "LP rewards"
				opt.Description = "Volume-weighted liquidity provider incentives compounded automatically into Earth DEX pools."
			case types.HandlerCommunityPool:
				opt.Title = "Emergency fund"
				opt.Description = "Protocol community pool reserve governed by on-chain proposals for emergencies and public goods."
			default:
				if t, d, ok := splitLegacyTitleAndDescription(opt.Description); ok {
					opt.Title = t
					opt.Description = d
				} else if opt.Description != "" {
					opt.Title = truncateUTF8Bytes(opt.Description, types.MaxTitleLen)
				}
			}
			if opt.Title != "" {
				toUpdate = append(toUpdate, opt)
			}
			return false, nil
		})
		if err != nil {
			return err
		}
		for _, opt := range toUpdate {
			if err := k.Options.Set(ctx, optionKey(stream, opt.Id), opt); err != nil {
				return err
			}
		}
	}
	return nil
}
