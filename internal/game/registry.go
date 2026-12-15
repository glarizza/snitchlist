package game

// The question-type registry (spec 20261214-count-and-head-to-head, C7;
// simplified by spec 20261214-uniform-question-types): every question type declares
// its kind, its option count, its attempt cap, its base points and which
// hints may fire. There is no "role": every type is a question dealt as its
// own slot (owner ruling 20261214). Option counts and attempt caps come from
// the two env knobs except where a type is definitional — the matchup is
// two titles and the count type's four buckets are its answer space.
// Answer identity stays (content, type) — options remain incidental
// (playtest feedback 20261214); the registry never touches that.

type questionDef struct {
	Kind        string // KindUser | KindMedia | KindNumeric
	Options     int    // 0 => the ROUND_OPTIONS env knob
	MaxAttempts int    // 0 => the GUESSES_PER_ROUND env knob
	BasePoints  int    // 0 => default scoring (100 first-try, 50 retry)
	FiftyHint   bool
	FPHint      bool
}

var questionDefs = map[string]questionDef{
	QWhoWatched:    {Kind: KindUser, FiftyHint: true, FPHint: true},
	QWhoDidntWatch: {Kind: KindUser, FiftyHint: true, FPHint: false},
	QWhichWatched:  {Kind: KindMedia, FiftyHint: true, FPHint: true},
	QWhoRequested:  {Kind: KindUser, FiftyHint: true, FPHint: true},
	// One-shot content-vs-content coin flip: a wrong first guess IS the
	// answer, so no retry (and no hints: 50/50 on two options would hand
	// it over, and there is no anchor person for the fingerprint hint).
	QHeadToHead: {Kind: KindMedia, Options: 2, MaxAttempts: 1, BasePoints: 50},
	// Bonus-origin grains are ordinary questions now; they keep their
	// historical Rare scoring and their reduced-by-design option sets.
	QBonusOtherWatch: {Kind: KindUser, BasePoints: 25, FiftyHint: true, FPHint: true},
	QBonusOtherTitle: {Kind: KindMedia, BasePoints: 25, FiftyHint: true, FPHint: true},
	QBonusOtherReq:   {Kind: KindUser, BasePoints: 25, FiftyHint: true, FPHint: true},
	QBonusCount:      {Kind: KindNumeric, Options: 4, BasePoints: 25},
}

func defOf(qt string) questionDef { return questionDefs[qt] }

// WatchTypes is the rotation of the everyday grains.
func WatchTypes() []string {
	return []string{QWhoWatched, QWhichWatched, QWhoDidntWatch, QHeadToHead}
}

// RareTypes is the rare-grain pool: dealt on the same probability gate,
// whichever grain the shuffle lands on (spec 20261214-uniform U2).
func RareTypes() []string {
	return []string{QWhoRequested, QBonusOtherTitle, QBonusOtherReq,
		QBonusOtherWatch, QBonusCount}
}

// OptionsFor resolves the option count: registry value wins, else the
// player's configured ROUND_OPTIONS knob.
func OptionsFor(qt string, global int) int {
	if d, ok := questionDefs[qt]; ok && d.Options > 0 {
		return d.Options
	}
	return global
}

// MaxAttemptsFor resolves the attempt cap: registry value wins, else the
// player's configured guess count.
func MaxAttemptsFor(qt string, global int) int {
	if d, ok := questionDefs[qt]; ok && d.MaxAttempts > 0 {
		return d.MaxAttempts
	}
	return global
}

// BasePointsFor returns the type's first-try base, or 0 for default scoring.
func BasePointsFor(qt string) int {
	if d, ok := questionDefs[qt]; ok {
		return d.BasePoints
	}
	return 0
}

// FiftyHintOK / FingerprintHintOK gate the hint buttons per type.
func FiftyHintOK(qt string) bool {
	d, ok := questionDefs[qt]
	return ok && d.FiftyHint
}

func FingerprintHintOK(qt string) bool {
	d, ok := questionDefs[qt]
	return ok && d.FPHint
}
