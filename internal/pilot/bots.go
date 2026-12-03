package pilot

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mrberggg/heron/internal/forge"
)

// Bot is a review bot heron recognizes on MRs: Greptile, CodeRabbit and the like.
type Bot struct {
	Name string
	User string
	// Score finds the bot's score in its notes (first group), and Max is the
	// best score; nil for a bot that doesn't post one.
	Score *regexp.Regexp
	Max   int
}

// BotScore is a bot's latest score on an MR.
type BotScore struct {
	Name  string    `json:"name"`
	Score int       `json:"score"`
	Max   int       `json:"max"`
	At    time.Time `json:"at"`
}

func (s BotScore) String() string { return fmt.Sprintf("%d/%d", s.Score, s.Max) }

// Perfect reports a top score.
func (s BotScore) Perfect() bool { return s.Score >= s.Max }

func botFor(bots []Bot, user string) (Bot, bool) {
	i := slices.IndexFunc(bots, func(b Bot) bool { return b.User == user })
	if i < 0 {
		return Bot{}, false
	}
	return bots[i], true
}

// botScores is each scoring bot's latest score.
func botScores(discussions []forge.Discussion, bots []Bot) []BotScore {
	latest := map[string]BotScore{}
	for _, d := range discussions {
		for _, n := range d.Notes {
			bot, ok := botFor(bots, n.Author.Username)
			if !ok || bot.Score == nil {
				continue
			}
			match := bot.Score.FindStringSubmatch(n.Body)
			if len(match) < 2 {
				continue
			}
			score, err := strconv.Atoi(match[1])
			if err != nil {
				continue
			}
			if prev, seen := latest[bot.Name]; !seen || n.UpdatedAt.After(prev.At) {
				latest[bot.Name] = BotScore{Name: bot.Name, Score: score, Max: bot.Max, At: n.UpdatedAt}
			}
		}
	}
	var out []BotScore
	for _, bot := range bots {
		if s, ok := latest[bot.Name]; ok {
			out = append(out, s)
		}
	}
	return out
}

// BotThreads counts open threads a review bot started.
func (m MR) BotThreads() int {
	n := 0
	for _, t := range m.Threads {
		if t.Bot != "" {
			n++
		}
	}
	return n
}

// LowestScore is the bot score furthest from perfect.
func (m MR) LowestScore() (BotScore, bool) {
	if len(m.Scores) == 0 {
		return BotScore{}, false
	}
	return slices.MinFunc(m.Scores, func(a, b BotScore) int {
		return a.Score*b.Max - b.Score*a.Max
	}), true
}

// ScoresPerfect reports that every bot that scored gave a top score, and at least one did.
func (m MR) ScoresPerfect() bool {
	low, ok := m.LowestScore()
	return ok && low.Perfect()
}

func (m MR) threadAuthors() (bots []string, botThreads int, other string) {
	for _, t := range m.Threads {
		switch {
		case t.Bot != "":
			botThreads++
			if !slices.Contains(bots, t.Bot) {
				bots = append(bots, t.Bot)
			}
		case other == "":
			other = t.Author
		}
	}
	return bots, botThreads, other
}

func joinNames(names []string, sep string) string { return strings.Join(names, sep) }
