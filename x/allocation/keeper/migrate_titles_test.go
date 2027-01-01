package keeper

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/earth-network/earth/x/allocation/types"
)

func TestOptionTitleValidationAndLegacySplit(t *testing.T) {
	e := newTestEnv(t)
	require.NoError(t, e.k.InitGenesis(e.ctx, *types.DefaultGenesis()))
	ms := NewMsgServerImpl(e.k)
	_, alice := e.addr("alice")

	// Reject oversized title before taking fee.
	_, err := ms.AddAddressOption(e.ctx, &types.MsgAddAddressOption{
		Submitter:   alice,
		Stream:      types.STREAM_ID_CARETAKER,
		Recipient:   alice,
		Title:       strings.Repeat("t", types.MaxTitleLen+1),
		Description: "Valid description",
	})
	require.ErrorIs(t, err, types.ErrTitleTooLong)
	require.True(t, e.bank.burned.IsZero(), "fee must not be burned for rejected title")

	// Explicit title + description stored verbatim.
	res1, err := ms.AddAddressOption(e.ctx, &types.MsgAddAddressOption{
		Submitter:   alice,
		Stream:      types.STREAM_ID_CARETAKER,
		Recipient:   alice,
		Title:       "@maya Synth Art",
		Description: "Weekly open-source synth packs for Earth.",
	})
	require.NoError(t, err)
	opt1, err := e.k.Options.Get(e.ctx, optionKey(types.STREAM_ID_CARETAKER, res1.Id))
	require.NoError(t, err)
	require.Equal(t, "@maya Synth Art", opt1.Title)
	require.Equal(t, "Weekly open-source synth packs for Earth.", opt1.Description)

	// Client omitting Title but packing "Title — Description" splits cleanly.
	res2, err := ms.AddAddressOption(e.ctx, &types.MsgAddAddressOption{
		Submitter:   alice,
		Stream:      types.STREAM_ID_CARETAKER,
		Recipient:   alice,
		Description: "Zoo Casino — Human-unique weekly lottery jackpot",
	})
	require.NoError(t, err)
	opt2, err := e.k.Options.Get(e.ctx, optionKey(types.STREAM_ID_CARETAKER, res2.Id))
	require.NoError(t, err)
	require.Equal(t, "Zoo Casino", opt2.Title)
	require.Equal(t, "Human-unique weekly lottery jackpot", opt2.Description)
}
