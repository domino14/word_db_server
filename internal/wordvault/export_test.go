package wordvault

import (
	"bytes"
	"encoding/csv"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/matryer/is"

	pb "github.com/domino14/word_db_server/api/rpc/wordvault"
	"github.com/domino14/word_db_server/internal/auth"
	"github.com/domino14/word_db_server/internal/searchserver"
	"github.com/domino14/word_db_server/internal/stores/models"
)

func TestExportCards(t *testing.T) {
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

	export := func() [][]string {
		res, err := s.ExportCards(ctx, connect.NewRequest(&pb.ExportCardsRequest{Lexicon: "NWL23"}))
		is.NoErr(err)
		records, err := csv.NewReader(bytes.NewReader(res.Msg.Csv)).ReadAll()
		is.NoErr(err)
		is.Equal(records[0], exportHeader)
		is.Equal(int(res.Msg.NumCards), len(records)-1)
		return records[1:]
	}
	is.Equal(len(export()), 0)

	deck, err := s.AddDeck(ctx, connect.NewRequest(&pb.AddDeckRequest{Name: `Short, "easy"`, Lexicon: "NWL23"}))
	is.NoErr(err)
	_, err = s.AddCards(ctx, connect.NewRequest(&pb.AddCardsRequest{Lexicon: "NWL23", Alphagrams: []string{"NRU"}}))
	is.NoErr(err)
	_, err = s.AddCards(ctx, connect.NewRequest(&pb.AddCardsRequest{
		Lexicon: "NWL23", Alphagrams: []string{"ACT"}, DeckId: uint64(deck.Msg.Deck.Id)}))
	is.NoErr(err)
	scored, err := s.ScoreCard(ctx, connect.NewRequest(&pb.ScoreCardRequest{
		Score: pb.Score_SCORE_AGAIN, Lexicon: "NWL23", Alphagram: "NRU"}))
	is.NoErr(err)

	rows := export()
	is.Equal(len(rows), 2)
	// Never reviewed.
	is.Equal(rows[0], []string{"ACT", "ACT CAT", `Short, "easy"`, "new", "2024-09-22T23:00:00Z",
		"", "", "0", "0", "", ""})
	is.Equal(rows[1][:4], []string{"NRU", "RUN URN", "Default Deck", "review"})
	is.Equal(rows[1][4], scored.Msg.NextScheduled.AsTime().Format(time.RFC3339))
	is.Equal(rows[1][5], "2024-09-22T23:00:00Z")
	is.Equal(rows[1][6:8], []string{"1", "1"})
	is.True(rows[1][9] != "" && rows[1][10] != "")

	// Another user's export has none of these cards.
	other := auth.StoreUserInContext(ctx, 43, "someone", false)
	res, err := s.ExportCards(other, connect.NewRequest(&pb.ExportCardsRequest{Lexicon: "NWL23"}))
	is.NoErr(err)
	is.Equal(res.Msg.NumCards, uint32(0))
}

// More cards than fit in one page all come out, once each.
func TestExportCardsPages(t *testing.T) {
	is := is.New(t)
	is.NoErr(RecreateTestDB())
	ctx := ctxForTests()
	dbPool, err := pgxpool.New(ctx, testDBURI(true))
	is.NoErr(err)
	defer dbPool.Close()
	s := NewServer(DefaultConfig, dbPool, models.New(dbPool), &searchserver.Server{Config: DefaultConfig})

	const n = 2*exportPageSize + 7
	_, err = dbPool.Exec(ctx, `INSERT INTO wordvault_cards(user_id, lexicon_name, alphagram, next_scheduled)
		SELECT 42, 'NWL23', 'X' || i, now() FROM generate_series(1, $1::int) i`, n)
	is.NoErr(err)
	res, err := s.ExportCards(ctx, connect.NewRequest(&pb.ExportCardsRequest{Lexicon: "NWL23"}))
	is.NoErr(err)
	is.Equal(res.Msg.NumCards, uint32(n))
	records, err := csv.NewReader(bytes.NewReader(res.Msg.Csv)).ReadAll()
	is.NoErr(err)
	seen := map[string]bool{}
	for _, r := range records[1:] {
		seen[r[0]] = true
	}
	is.Equal(len(seen), n)
}
