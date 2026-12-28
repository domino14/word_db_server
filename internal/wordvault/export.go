package wordvault

import (
	"bytes"
	"context"
	"encoding/csv"
	"math"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/open-spaced-repetition/go-fsrs/v4"

	searchpb "github.com/domino14/word_db_server/api/rpc/wordsearcher"
	pb "github.com/domino14/word_db_server/api/rpc/wordvault"
	"github.com/domino14/word_db_server/internal/auth"
	"github.com/domino14/word_db_server/internal/searchserver"
	"github.com/domino14/word_db_server/internal/stores/models"
)

const exportPageSize = 5000

// People's scripts and spreadsheets will rely on these: add new columns at the
// end, and don't rename or reorder them.
var exportHeader = []string{"alphagram", "words", "deck", "state", "due",
	"last_reviewed", "interval_days", "reviews", "lapses", "stability", "difficulty"}

// exportRow is a card's CSV row. Times are RFC 3339 in UTC, and the columns
// that mean nothing for a card that was never reviewed are empty.
func exportRow(row models.GetCardsForExportRow, words []string) []string {
	card := row.FsrsCard.Card
	deck := row.DeckName
	if deck == "" {
		deck = "Default Deck"
	}
	due := row.NextScheduled.Time
	var lastReviewed, interval, stability, difficulty string
	if card.State != fsrs.New {
		stability = strconv.FormatFloat(card.Stability, 'f', 2, 64)
		difficulty = strconv.FormatFloat(card.Difficulty, 'f', 2, 64)
		if !card.LastReview.IsZero() {
			lastReviewed = card.LastReview.UTC().Format(time.RFC3339)
			days := math.Round(due.Sub(card.LastReview).Hours() / 24)
			interval = strconv.FormatFloat(days, 'f', 0, 64)
		}
	}
	return []string{
		row.Alphagram,
		strings.Join(words, " "),
		deck,
		strings.ToLower(card.State.String()),
		due.UTC().Format(time.RFC3339),
		lastReviewed,
		interval,
		strconv.FormatUint(card.Reps, 10),
		strconv.FormatUint(card.Lapses, 10),
		stability,
		difficulty,
	}
}

// wordsForAlphagrams returns each alphagram's words. Alphagrams that are no
// longer in the lexicon are left out.
func (s *Server) wordsForAlphagrams(ctx context.Context, lexicon string, alphagrams []string) (map[string][]string, error) {
	resp, err := s.WordSearchServer.Search(ctx, connect.NewRequest(searchserver.WordSearch(
		[]*searchpb.SearchRequest_SearchParam{
			searchserver.SearchDescLexicon(lexicon),
			searchserver.SearchDescAlphagramList(alphagrams),
		}, false)))
	if err != nil {
		return nil, err
	}
	words := make(map[string][]string, len(alphagrams))
	for _, a := range resp.Msg.Alphagrams {
		for _, w := range a.Words {
			words[a.Alphagram] = append(words[a.Alphagram], w.Word)
		}
	}
	return words, nil
}

func (s *Server) ExportCards(ctx context.Context, req *connect.Request[pb.ExportCardsRequest]) (
	*connect.Response[pb.ExportCardsResponse], error) {
	user := auth.UserFromContext(ctx)
	if user == nil {
		return nil, unauthenticated("user not authenticated")
	}
	if req.Msg.Lexicon == "" {
		return nil, invalidArgError("need a lexicon")
	}

	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	if err := w.Write(exportHeader); err != nil {
		return nil, err
	}

	var numCards uint32
	after := ""
	for {
		rows, err := s.Queries.GetCardsForExport(ctx, models.GetCardsForExportParams{
			UserID:         int64(user.DBID),
			LexiconName:    req.Msg.Lexicon,
			AfterAlphagram: after,
			Limit:          exportPageSize,
		})
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			break
		}
		alphagrams := make([]string, len(rows))
		for i := range rows {
			alphagrams[i] = rows[i].Alphagram
		}
		words, err := s.wordsForAlphagrams(ctx, req.Msg.Lexicon, alphagrams)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if err := w.Write(exportRow(row, words[row.Alphagram])); err != nil {
				return nil, err
			}
		}
		numCards += uint32(len(rows))
		after = alphagrams[len(alphagrams)-1]
		if len(rows) < exportPageSize {
			break
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, err
	}
	return connect.NewResponse(&pb.ExportCardsResponse{Csv: buf.Bytes(), NumCards: numCards}), nil
}
