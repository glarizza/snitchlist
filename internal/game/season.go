package game

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Season windows (M5 seasonal challenges). A season is named by the year it
// STARTS in: "Winter 2026" runs Dec 1 2026 – Feb 28/29 2027, "Spring 2026"
// runs Mar 1 – May 31 2026. Windows are half-open [Start, End).
type Season struct {
	Name  string // "Spring" | "Summer" | "Fall" | "Winter"
	Year  int    // year the season starts in
	Start time.Time
	End   time.Time // exclusive
}

// Label renders the human name, e.g. "Winter 2026".
func (s Season) Label() string { return fmt.Sprintf("%s %d", s.Name, s.Year) }

// SeasonFor returns the season containing t (in the given location).
func SeasonFor(t time.Time, loc *time.Location) Season {
	l := t.In(loc)
	y, m, _ := l.Date()
	switch {
	case m >= 3 && m <= 5:
		return newSeason("Spring", y)
	case m >= 6 && m <= 8:
		return newSeason("Summer", y)
	case m >= 9 && m <= 11:
		return newSeason("Fall", y)
	default:
		// Dec belongs to the winter starting this year; Jan/Feb belong
		// to the winter that started the year before.
		winterYear := y
		if m <= 2 {
			winterYear = y - 1
		}
		return newSeason("Winter", winterYear)
	}
}

func newSeason(name string, year int) Season {
	var start time.Time
	switch name {
	case "Spring":
		start = time.Date(year, 3, 1, 0, 0, 0, 0, time.UTC)
	case "Summer":
		start = time.Date(year, 6, 1, 0, 0, 0, 0, time.UTC)
	case "Fall":
		start = time.Date(year, 9, 1, 0, 0, 0, 0, time.UTC)
	default: // Winter
		start = time.Date(year, 12, 1, 0, 0, 0, 0, time.UTC)
	}
	return Season{Name: name, Year: year, Start: start, End: start.AddDate(0, 3, 0)}
}

// ParseSeason parses "Winter 2026"-style labels.
func ParseSeason(label string) (Season, error) {
	parts := strings.Fields(label)
	if len(parts) != 2 {
		return Season{}, fmt.Errorf("bad season label %q", label)
	}
	year, err := strconv.Atoi(parts[1])
	if err != nil {
		return Season{}, fmt.Errorf("bad season label %q: %w", label, err)
	}
	switch parts[0] {
	case "Spring", "Summer", "Fall", "Winter":
	default:
		return Season{}, fmt.Errorf("unknown season %q", parts[0])
	}
	return newSeason(parts[0], year), nil
}

// RecentSeasonLabels lists season labels around now, newest first — the UI
// offers the current season and a few past ones.
func RecentSeasonLabels(now time.Time, loc *time.Location, count int) []string {
	cur := SeasonFor(now, loc)
	out := []string{cur.Label()}
	name := cur.Name
	year := cur.Year
	for len(out) < count {
		// Walk back one season.
		switch name {
		case "Spring":
			name, year = "Winter", year-1
		case "Summer":
			name = "Spring"
		case "Fall":
			name = "Summer"
		case "Winter":
			// Winter Y started in Dec Y; the season before it is Fall Y.
			name = "Fall"
		}
		out = append(out, fmt.Sprintf("%s %d", name, year))
	}
	return out
}
