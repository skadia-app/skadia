package database_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type workoutStore struct {
	owner *pgxpool.Pool
	db    *database.DB
	user  string
}

func newWorkoutStore(t *testing.T) workoutStore {
	t.Helper()
	s := workoutStore{owner: testdb.Open(t), user: uuid.NewString()}
	if _, err := s.owner.Exec(t.Context(), `INSERT INTO users (id, username, registration_source) VALUES ($1, $1::uuid::text, 'test')`, s.user); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.owner.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, s.user) })
	pool, accounts := strict.Open(t)
	s.db = &database.DB{Pool: pool, Accounts: accounts}
	return s
}

func (s workoutStore) upsert(t *testing.T, workout model.WorkoutRecord, steps ...model.WorkoutStepRecord) string {
	t.Helper()
	id, err := s.db.UpsertWorkout(dbaccount.As(t.Context(), s.user), s.user, workout, steps)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func strengthWorkout() (model.WorkoutRecord, model.WorkoutStepRecord, model.WorkoutStepRecord) {
	return model.WorkoutRecord{Name: new("Strength"), Sport: new(int16(10)), NumValidSteps: new(int16(2)), PoolLengthM: new(33.33)},
		model.WorkoutStepRecord{MessageIndex: 0, TargetValue: new(int32(12)), ExerciseWeightKg: new(22.7)},
		model.WorkoutStepRecord{MessageIndex: 1, Notes: new("Slow")}
}

func TestUpsertWorkoutStoresEachContentOnce(t *testing.T) {
	s := newWorkoutStore(t)
	workout, first, second := strengthWorkout()
	id := s.upsert(t, workout, first, second)

	capable := workout
	capable.Capabilities = new(int64(32))
	if got := s.upsert(t, capable, second, first); got != id {
		t.Error("the order of the messages or the capabilities make another workout")
	}
	renamed := workout
	renamed.Description = new("Second block")
	heavier := first
	heavier.ExerciseWeightKg = new(25.0)
	seen := map[string]bool{id: true, s.upsert(t, renamed, first, second): true, s.upsert(t, workout, heavier, second): true, s.upsert(t, workout, first): true}
	if len(seen) != 4 {
		t.Errorf("%d workouts for four contents", len(seen))
	}
	_, steps, _, err := s.db.GetWorkout(dbaccount.As(t.Context(), s.user), id, s.user)
	if err != nil || len(steps) != 2 || *steps[0].TargetValue != 12 || steps[1].Notes == nil {
		t.Errorf("stored steps %+v, %v", steps, err)
	}
	// Another hash for the same content would store every workout again.
	var hash string
	if err := s.owner.QueryRow(t.Context(), `SELECT source_hash FROM workouts WHERE id = $1`, id).Scan(&hash); err != nil || hash != "0516e17f015c98bb59806d7dd2a40888a553c2da4abd6d11530d684e167d3dac" {
		t.Errorf("content hash %s, %v", hash, err)
	}
}

// Workouts of earlier versions are identified by name, sport and number of
// steps. The same content continues to use them, other content leaves them.
func TestUpsertWorkoutKeepsWorkoutsOfEarlierVersions(t *testing.T) {
	workout, first, second := strengthWorkout()
	nameless := model.WorkoutRecord{}
	for _, tc := range []struct {
		name    string
		workout model.WorkoutRecord
		key     string
	}{
		{"named", workout, "Strength|10|255|2"},
		{"without values", nameless, "|255|255|65535"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newWorkoutStore(t)
			earlier := s.upsert(t, tc.workout, first, second)
			if _, err := s.owner.Exec(t.Context(), `UPDATE workouts SET source_hash = $2 WHERE id = $1`,
				earlier, fmt.Sprintf("%x", sha256.Sum256([]byte(tc.key)))); err != nil {
				t.Fatal(err)
			}
			heavier := first
			heavier.ExerciseWeightKg = new(25.0)
			if other := s.upsert(t, tc.workout, heavier, second); other == earlier {
				t.Error("other content uses the earlier workout")
			}
			for range 2 {
				if same := s.upsert(t, tc.workout, first, second); same != earlier {
					t.Error("the same content does not use the earlier workout")
				}
			}
			var weight float64
			if err := s.owner.QueryRow(t.Context(), `SELECT exercise_weight_kg FROM workout_steps WHERE workout_id = $1 AND message_index = 0`, earlier).Scan(&weight); err != nil || float32(weight) != 22.7 {
				t.Errorf("weight of the earlier workout %v, %v", weight, err)
			}
		})
	}
}

func TestUpsertWorkoutConcurrently(t *testing.T) {
	s := newWorkoutStore(t)
	workout, first, second := strengthWorkout()
	ids, errs := make([]string, 8), make([]error, 8)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			ids[i], errs[i] = s.db.UpsertWorkout(dbaccount.As(t.Context(), s.user), s.user, workout, []model.WorkoutStepRecord{first, second})
		})
	}
	wg.Wait()
	for i, id := range ids {
		if errs[i] != nil || id != ids[0] {
			t.Errorf("import %d: %s, %v", i, id, errs[i])
		}
	}
	var steps int
	if err := s.owner.QueryRow(t.Context(), `SELECT count(*) FROM workout_steps WHERE workout_id = $1`, ids[0]).Scan(&steps); err != nil || steps != 2 {
		t.Errorf("%d steps, %v", steps, err)
	}
}
