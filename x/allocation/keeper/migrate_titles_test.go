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

	// Legacy client omitting Title but packing "Title — Description" splits cleanly.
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

func TestMigrateOptionTitlesBackfillsExistingOptions(t *testing.T) {
	e := newTestEnv(t)
	require.NoError(t, e.k.InitGenesis(e.ctx, *types.DefaultGenesis()))

	// Simulate pre-v3.1.0 Zoo Casino option #2 stored with empty Title.
	_, recip := e.addr("zoo")
	zooID, err := e.k.appendOption(e.ctx, types.STREAM_ID_CARETAKER, types.AllocationOption{
		Description: "Zoo Casino — Human-unique weekly lottery jackpot (100% flows to player prizes, burns ERTH)",
		Kind:        types.ALLOCATION_KIND_ADDRESS,
		Recipient:   recip,
	})
	require.NoError(t, err)
	require.Equal(t, uint64(2), zooID)

	// Run v3.1.0 migration.
	require.NoError(t, e.k.MigrateOptionTitles(e.ctx))

	ct1, err := e.k.Options.Get(e.ctx, optionKey(types.STREAM_ID_CARETAKER, 1))
	require.NoError(t, err)
	require.Equal(t, "Registration rewards", ct1.Title)
	require.Contains(t, ct1.Description, "passport registration")

	ct2, err := e.k.Options.Get(e.ctx, optionKey(types.STREAM_ID_CARETAKER, 2))
	require.NoError(t, err)
	require.Equal(t, "Zoo Casino", ct2.Title)
	require.Equal(t, "Human-unique weekly lottery jackpot (100% flows to player prizes, burns ERTH)", ct2.Description)

	gw1, err := e.k.Options.Get(e.ctx, optionKey(types.STREAM_ID_GROUNDWORKS, 1))
	require.NoError(t, err)
	require.Equal(t, "LP rewards", gw1.Title)
	require.Contains(t, gw1.Description, "DEX pools")

	gw2, err := e.k.Options.Get(e.ctx, optionKey(types.STREAM_ID_GROUNDWORKS, 2))
	require.NoError(t, err)
	require.Equal(t, "Emergency fund", gw2.Title)
	require.Contains(t, gw2.Description, "community pool")

	// Idempotent on second run and invariants remain valid.
	require.NoError(t, e.k.MigrateOptionTitles(e.ctx))
	for _, stream := range types.Streams {
		wrep, err := e.k.CheckStreamWeight(e.ctx, stream)
		require.NoError(t, err)
		require.False(t, wrep.Broken())
	}
	rep, err := e.k.CheckSolvency(e.ctx)
	require.NoError(t, err)
	require.False(t, rep.Broken())
}
