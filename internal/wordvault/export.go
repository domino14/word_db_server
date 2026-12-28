package wordvault

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/open-spaced-repetition/go-fsrs/v4"

	searchpb "github.com/domino14/word_db_server/api/rpc/wordsearcher"
	pb "github.com/domino14/word_db_server/api/rpc/wordvault"
	"github.com/domino14/word_db_server/internal/auth"
	"github.com/domino14/word_db_server/internal/searchserver"
	"github.com/domino14/word_db_server/internal/stores"
	"github.com/domino14/word_db_server/internal/stores/models"
)

const exportPageSize = 5000

// People's scripts and spreadsheets will rely on these: add new columns at the
// end, and don't rename or reorder them. The same goes for the JSON fields of
// the review history.
var exportHeader = []string{"alphagram", "words", "deck", "state", "due",
	"last_reviewed", "interval_days", "reviews", "lapses", "stability", "difficulty"}

// exportHistoryColumn is added after exportHeader if it's asked for.
const exportHistoryColumn = "review_history"

// exportReview is one review in the review history. State, ScheduledDays,
// Stability and Difficulty are the card's from just before the review.
type exportReview struct {
	ReviewedAt    time.Time `json:"reviewed_at"`
	Rating        string    `json:"rating"`
	State         string    `json:"state"`
	ScheduledDays uint64    `json:"scheduled_days"`
	Stability     float64   `json:"stability"`
	Difficulty    float64   `json:"difficulty"`
}

// exportImport stands in for the reviews a card had before it was imported
// from Cardbox, of which only totals are known.
type exportImport struct {
	ImportedAt   time.Time  `json:"cardbox_imported_at"`
	NumCorrect   int        `json:"correct"`
	NumIncorrect int        `json:"incorrect"`
	Streak       int        `json:"streak"`
	LastCorrect  *time.Time `json:"last_correct,omitempty"`
	Cardbox      int        `json:"cardbox"`
}

func exportHistory(reviewLog []stores.ReviewLog) (string, error) {
	round := func(x float64) float64 { return math.Round(x*1e4) / 1e4 }
	entries := make([]any, len(reviewLog))
	for i, rl := range reviewLog {
		if il := rl.ImportLog; il != nil {
			e := exportImport{
				ImportedAt:   il.ImportedDate.UTC().Truncate(time.Second),
				NumCorrect:   il.NumCorrect,
				NumIncorrect: il.NumIncorrect,
				Streak:       il.Streak,
				Cardbox:      il.CardboxAtImport,
			}
			// The importer stores the Unix epoch for "never".
			if il.LastCorrect.Unix() > 0 {
				last := il.LastCorrect.UTC()
				e.LastCorrect = &last
			}
			entries[i] = e
			continue
		}
		entries[i] = exportReview{
			ReviewedAt:    rl.Review.UTC().Truncate(time.Second),
			Rating:        strings.ToLower(rl.Rating.String()),
			State:         strings.ToLower(rl.State.String()),
			ScheduledDays: rl.ScheduledDays,
			Stability:     round(rl.Stability),
			Difficulty:    round(rl.Difficulty),
		}
	}
	bts, err := json.Marshal(entries)
	return string(bts), err
}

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

	rows, err := s.Queries.GetCardsForExport(ctx, models.GetCardsForExportParams{
		UserID:         int64(user.DBID),
		LexiconName:    req.Msg.Lexicon,
		AfterAlphagram: req.Msg.PageToken,
		Limit:          exportPageSize,
	})
	if err != nil {
		return nil, err
	}
	alphagrams := make([]string, len(rows))
	for i := range rows {
		alphagrams[i] = rows[i].Alphagram
	}
	var words map[string][]string
	histories := map[string]string{}
	if len(rows) > 0 {
		words, err = s.wordsForAlphagrams(ctx, req.Msg.Lexicon, alphagrams)
		if err != nil {
			return nil, err
		}
		if req.Msg.IncludeReviewHistory {
			cards, err := s.Queries.GetCards(ctx, models.GetCardsParams{
				UserID:      int64(user.DBID),
				LexiconName: req.Msg.Lexicon,
				Alphagrams:  alphagrams,
			})
			if err != nil {
				return nil, err
			}
			for _, c := range cards {
				histories[c.Alphagram], err = exportHistory(c.ReviewLog)
				if err != nil {
					return nil, err
				}
			}
		}
	}

	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	write := func(record []string, history string) error {
		if req.Msg.IncludeReviewHistory {
			record = append(slices.Clone(record), history)
		}
		return w.Write(record)
	}
	if req.Msg.PageToken == "" {
		if err := write(exportHeader, exportHistoryColumn); err != nil {
			return nil, err
		}
	}
	for _, row := range rows {
		if err := write(exportRow(row, words[row.Alphagram]), histories[row.Alphagram]); err != nil {
			return nil, err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, err
	}
	resp := &pb.ExportCardsResponse{Csv: buf.Bytes(), NumCards: uint32(len(rows))}
	if len(rows) == exportPageSize {
		resp.NextPageToken = alphagrams[len(alphagrams)-1]
	}
	return connect.NewResponse(resp), nil
}
