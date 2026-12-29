package wordvault

import (
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/matryer/is"

	pb "github.com/domino14/word_db_server/api/rpc/wordvault"
	"github.com/domino14/word_db_server/internal/searchserver"
	"github.com/domino14/word_db_server/internal/stores/models"
)

func TestMaxInterval(t *testing.T) {
	is := is.New(t)
	is.NoErr(RecreateTestDB())
	ctx := ctxForTests()
	dbPool, err := pgxpool.New(ctx, testDBURI(true))
	is.NoErr(err)
	defer dbPool.Close()

	s := NewServer(DefaultConfig, dbPool, models.New(dbPool), &searchserver.Server{Config: DefaultConfig})
	fakenower := &FakeNower{}
	s.Nower = fakenower
	fakenower.fakenow, _ = time.Parse(time.RFC3339, "2024-09-22T23:00:00Z")

	params := func(maxDays uint32) *pb.FsrsParameters {
		return &pb.FsrsParameters{
			RequestRetention: 0.9,
			Scheduler:        pb.FsrsScheduler_FSRS_SCHEDULER_LONG_TERM,
			MaxIntervalDays:  maxDays,
		}
	}
	setGlobal := func(maxDays uint32) error {
		_, err := s.EditFsrsParameters(ctx, connect.NewRequest(&pb.EditFsrsParametersRequest{Parameters: params(maxDays)}))
		return err
	}
	getGlobal := func() uint32 {
		res, err := s.GetFsrsParameters(ctx, connect.NewRequest(&pb.GetFsrsParametersRequest{}))
		is.NoErr(err)
		return res.Msg.Parameters.MaxIntervalDays
	}

	is.Equal(getGlobal(), uint32(DefaultMaxIntervalDays))
	is.NoErr(setGlobal(20))
	is.Equal(getGlobal(), uint32(20))
	// A client that doesn't know about the setting doesn't change it.
	is.NoErr(setGlobal(0))
	is.Equal(getGlobal(), uint32(20))
	is.True(setGlobal(MaxMaxIntervalDays+1) != nil)

	added, err := s.AddDeck(ctx, connect.NewRequest(&pb.AddDeckRequest{Name: "Deck", Lexicon: "NWL23"}))
	is.NoErr(err)
	deckID := added.Msg.Deck.Id
	setDeck := func(maxDays uint32) {
		res, err := s.EditDeck(ctx, connect.NewRequest(&pb.EditDeckRequest{
			Id: deckID, Name: "Deck", FsrsParametersOverride: params(maxDays)}))
		is.NoErr(err)
		is.Equal(res.Msg.Deck.FsrsParametersOverride.MaxIntervalDays, maxDays)
		decks, err := s.GetDecks(ctx, connect.NewRequest(&pb.GetDecksRequest{}))
		is.NoErr(err)
		is.Equal(decks.Msg.Decks[0].FsrsParametersOverride.MaxIntervalDays, maxDays)
	}

	_, err = s.AddCards(ctx, connect.NewRequest(&pb.AddCardsRequest{Lexicon: "NWL23", Alphagrams: []string{"NRU"}}))
	is.NoErr(err)
	_, err = s.AddCards(ctx, connect.NewRequest(&pb.AddCardsRequest{
		Lexicon: "NWL23", Alphagrams: []string{"ACT"}, DeckId: uint64(deckID)}))
	is.NoErr(err)
	// Scores the card as Easy each time it comes up, and returns its last interval.
	study := func(alphagram string) time.Duration {
		var ivl time.Duration
		for range 6 {
			res, err := s.ScoreCard(ctx, connect.NewRequest(&pb.ScoreCardRequest{
				Score: pb.Score_SCORE_EASY, Lexicon: "NWL23", Alphagram: alphagram}))
			is.NoErr(err)
			next := res.Msg.NextScheduled.AsTime()
			ivl = next.Sub(fakenower.fakenow)
			fakenower.fakenow = next
		}
		return ivl
	}
	const day = 24 * time.Hour
	is.True(study("NRU") <= 20*day)
	setDeck(40)
	ivl := study("ACT")
	is.True(ivl > 20*day && ivl <= 40*day)
	// A deck without its own maximum uses the account's.
	setDeck(0)
	is.True(study("ACT") <= 20*day)

	// Cards that are at the maximum can still be postponed.
	fakenower.fakenow = fakenower.fakenow.Add(30 * day)
	res, err := s.Postpone(ctx, connect.NewRequest(&pb.PostponeRequest{Lexicon: "NWL23", NumToPostpone: 2}))
	is.NoErr(err)
	is.Equal(res.Msg.NumPostponed, uint32(2))
	due, err := s.NextScheduledCount(ctx, connect.NewRequest(&pb.NextScheduledCountRequest{OnlyOverdue: true, Lexicon: "NWL23"}))
	is.NoErr(err)
	is.Equal(due.Msg.Breakdown["overdue"], uint32(0))
}
