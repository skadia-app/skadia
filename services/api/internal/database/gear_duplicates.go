package database

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// gearCandidate holds the recorded facts that tell two pieces of equipment
// apart.
type gearCandidate struct {
	ID, Name, Type, Scope, SubType, Brand, Model string
	ProviderID, Price, PurchaseDate              string
	Attributes                                   map[string]json.RawMessage
}

// FindGearDuplicates returns pairs of equipment that may be the same item
// recorded twice. It only suggests: names decide nothing, and a pair whose
// numbers or recorded facts differ, or that the user keeps apart, is left
// out. Parts are never suggested; several alike are the normal case there.
func (db *DB) FindGearDuplicates(ctx context.Context, userID string) ([][2]string, error) {
	pairs := [][2]string{}
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id::text, name, type, scope, COALESCE(sub_type,''), COALESCE(brand,''), COALESCE(model,''),
			       COALESCE(garmin_gear_id,''), COALESCE(purchase_price::text,''),
			       COALESCE((`+recordedGearDateSQL+`)::text,''), attributes
			  FROM gear WHERE user_id=$1 AND `+workshop.NotConvertedSQL+`
			   AND (`+workshop.ConfirmedSQL+` OR NOT `+workshopActiveSQL("$1")+`)
			 ORDER BY name, id`, userID)
		if err != nil {
			return fmt.Errorf("list equipment: %w", err)
		}
		items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[gearCandidate])
		if err != nil {
			return fmt.Errorf("list equipment: %w", err)
		}
		kept, err := listDistinctGear(ctx, tx, userID)
		if err != nil {
			return err
		}
		apart := map[[2]string]bool{}
		for _, p := range kept {
			apart[p.GearIDs] = true
		}
		for i, a := range items {
			for _, b := range items[i+1:] {
				if a.mayBe(b) && !apart[gearPair(a.ID, b.ID)] {
					pairs = append(pairs, [2]string{a.ID, b.ID})
				}
			}
		}
		return nil
	})
	return pairs, err
}

// mayBe reports whether both records can describe one item: alike names and
// no recorded fact that contradicts it.
func (a gearCandidate) mayBe(b gearCandidate) bool {
	if a.Type != b.Type || a.Scope != b.Scope || !alikeGearNames(a.Name, b.Name) {
		return false
	}
	for _, v := range [][2]string{{a.SubType, b.SubType}, {a.Brand, b.Brand}, {a.Model, b.Model},
		{a.ProviderID, b.ProviderID}, {a.Price, b.Price}, {a.PurchaseDate, b.PurchaseDate}} {
		x, y := strings.TrimSpace(v[0]), strings.TrimSpace(v[1])
		if x != "" && y != "" && !strings.EqualFold(x, y) {
			return false
		}
	}
	for key, value := range a.Attributes {
		if other, ok := b.Attributes[key]; ok && string(other) != string(value) {
			return false
		}
	}
	return true
}

// alikeGearNames accepts the same name in another spelling and typing
// errors within a word. Numbers and trailing letters ("Bike 2", "Wheels B",
// "Shoes II") tell specimens apart, so they have to agree.
func alikeGearNames(a, b string) bool {
	x, y := gearNameWords(a), gearNameWords(b)
	if len(x) == 0 || len(y) == 0 || !slices.Equal(specimenMarks(x), specimenMarks(y)) {
		return false
	}
	if strings.Join(x, "") == strings.Join(y, "") {
		return true
	}
	return slices.EqualFunc(x, y, func(v, w string) bool {
		r, s := []rune(v), []rune(w)
		return editDistance(r, s) <= min(3, max(len(r), len(s))/4)
	})
}

func gearNameWords(name string) []string {
	return strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
}

func specimenMarks(words []string) []string {
	var marks []string
	for i, w := range words {
		numbers := strings.FieldsFunc(w, func(r rune) bool { return !unicode.IsNumber(r) })
		if len(numbers) > 0 {
			marks = append(marks, numbers...)
		} else if i > 0 && (len([]rune(w)) == 1 || strings.Trim(w, "ivx") == "") {
			marks = append(marks, w)
		}
	}
	return marks
}

func editDistance(a, b []rune) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i, r := range a {
		diagonal := row[0]
		row[0] = i + 1
		for j, s := range b {
			replaced := diagonal
			if r != s {
				replaced++
			}
			diagonal = row[j+1]
			row[j+1] = min(replaced, row[j]+1, diagonal+1)
		}
	}
	return row[len(b)]
}

// DistinctGear is a pair of equipment the user keeps apart, in id order.
type DistinctGear struct {
	GearIDs   [2]string `json:"gear_ids"`
	CreatedAt time.Time `json:"created_at"`
}

func gearPair(a, b string) [2]string {
	if cmp.Less(b, a) {
		a, b = b, a
	}
	return [2]string{a, b}
}

// ListDistinctGear lists the pairs of current equipment kept apart.
func (db *DB) ListDistinctGear(ctx context.Context, userID string) ([]DistinctGear, error) {
	var pairs []DistinctGear
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		var err error
		pairs, err = listDistinctGear(ctx, tx, userID)
		return err
	})
	return pairs, err
}

func listDistinctGear(ctx context.Context, q Querier, userID string) ([]DistinctGear, error) {
	rows, err := q.Query(ctx, `
		SELECT p.gear_a::text, p.gear_b::text, p.created_at FROM gear_distinct_pairs p
		  JOIN gear a ON a.id=p.gear_a AND a.`+workshop.NotConvertedSQL+`
		  JOIN gear b ON b.id=p.gear_b AND b.`+workshop.NotConvertedSQL+`
		 WHERE p.user_id=$1 ORDER BY p.created_at DESC, p.gear_a, p.gear_b`, userID)
	if err != nil {
		return nil, fmt.Errorf("list distinct gear: %w", err)
	}
	pairs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (DistinctGear, error) {
		var p DistinctGear
		err := row.Scan(&p.GearIDs[0], &p.GearIDs[1], &p.CreatedAt)
		return p, err
	})
	if err != nil {
		return nil, fmt.Errorf("list distinct gear: %w", err)
	}
	return pairs, nil
}

// SetGearDistinct records that two items of the account are not the same,
// or withdraws that decision. Repeating either call changes nothing.
func (db *DB) SetGearDistinct(ctx context.Context, userID, a, b string, distinct bool) error {
	if a == b {
		return ErrGearMergeSelf
	}
	return db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		ids, err := lockGear(ctx, tx, userID, []string{a, b})
		if err != nil {
			return err
		}
		if len(ids) != 2 {
			return ErrGearNotFound
		}
		pair := gearPair(a, b)
		if distinct {
			_, err = tx.Exec(ctx, `INSERT INTO gear_distinct_pairs(user_id,gear_a,gear_b) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, userID, pair[0], pair[1])
		} else {
			_, err = tx.Exec(ctx, `DELETE FROM gear_distinct_pairs WHERE user_id=$1 AND gear_a=$2 AND gear_b=$3`, userID, pair[0], pair[1])
		}
		return err
	})
}
