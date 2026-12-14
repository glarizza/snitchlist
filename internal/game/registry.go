package game

// The question-type registry (spec 20261214-count-and-head-to-head, C7):
// every grain declares its kind, its ROLE (main or bonus), its attempt cap,
// its base points and which hints may fire. Roles and bases are data, so
// flipping a type between main and bonus (the owner's future "who_watched
// as a 4-option bonus" spec) is a one-line change, not a refactor.
// Answer identity stays (content, type) — options remain incidental
// (owner ruling 20261214); the registry never touches that.

const (
	roleMain  = "main"
	roleBonus = "bonus"
)

type questionDef struct {
	Kind        string // KindUser | KindMedia | KindNumeric
	Role        string // roleMain | roleBonus
	MaxAttempts int    // 0 => the player's configured guess count
	BasePoints  int    // 0 => default main scoring (100 first-try, 50 retry)
	FiftyHint   bool
	FPHint      bool
}

var questionDefs = map[string]questionDef{
	QWhoWatched:    {Kind: KindUser, Role: roleMain, FiftyHint: true, FPHint: true},
	QWhoDidntWatch: {Kind: KindUser, Role: roleMain, FiftyHint: true, FPHint: false},
	QWhichWatched:  {Kind: KindMedia, Role: roleMain, FiftyHint: true, FPHint: true},
	QWhoRequested:  {Kind: KindUser, Role: roleMain, FiftyHint: true, FPHint: true},
	// One-shot content-vs-content coin flip: a wrong first guess IS the
	// answer, so no retry (and no hints: 50/50 on two options would hand
	// it over, and there is no anchor person for the fingerprint hint).
	QHeadToHead:      {Kind: KindMedia, Role: roleMain, MaxAttempts: 1, BasePoints: 50},
	QBonusRequested:  {Kind: KindUser, Role: roleBonus, MaxAttempts: 1, FiftyHint: true, FPHint: true},
	QBonusOtherWatch: {Kind: KindUser, Role: roleBonus, MaxAttempts: 1, FiftyHint: true, FPHint: true},
	QBonusOtherTitle: {Kind: KindMedia, Role: roleBonus, MaxAttempts: 1, FiftyHint: true, FPHint: true},
	QBonusOtherReq:   {Kind: KindUser, Role: roleBonus, MaxAttempts: 1, FiftyHint: true, FPHint: true},
	QBonusCount:      {Kind: KindNumeric, Role: roleBonus, MaxAttempts: 1},
}

func defOf(qt string) questionDef { return questionDefs[qt] }

// MainTypes is the rotation order of main question types.
func MainTypes() []string {
	return []string{QWhoWatched, QWhichWatched, QWhoDidntWatch, QWhoRequested, QHeadToHead}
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
