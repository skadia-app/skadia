package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activitytitle"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (db *DB) UpsertWorkout(ctx context.Context, userID string, workout model.WorkoutRecord, steps []model.WorkoutStepRecord) (string, error) {
	if workout.SourceHash == "" {
		workout.SourceHash = "empty"
	}

	var workoutID string
	err := db.Pool.QueryRow(ctx, `
		INSERT INTO workouts (
			user_id, name, description, sport, sub_sport,
			capabilities, num_valid_steps, pool_length_m, pool_length_unit,
			source_hash
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT (user_id, source_hash) DO UPDATE SET
			name = EXCLUDED.name,
			description = EXCLUDED.description,
			sport = EXCLUDED.sport,
			sub_sport = EXCLUDED.sub_sport,
			capabilities = EXCLUDED.capabilities,
			num_valid_steps = EXCLUDED.num_valid_steps,
			pool_length_m = EXCLUDED.pool_length_m,
			pool_length_unit = EXCLUDED.pool_length_unit
		RETURNING id`,
		userID, workout.Name, workout.Description, workout.Sport, workout.SubSport,
		workout.Capabilities, workout.NumValidSteps, workout.PoolLengthM, workout.PoolLengthUnit,
		workout.SourceHash,
	).Scan(&workoutID)
	if err != nil {
		return "", fmt.Errorf("upsert workout: %w", err)
	}

	// Delete old steps before inserting new ones (prevents UNIQUE violation on re-import)
	_, err = db.Pool.Exec(ctx, `DELETE FROM workout_steps WHERE workout_id = $1`, workoutID)
	if err != nil {
		return "", fmt.Errorf("delete workout steps: %w", err)
	}

	if len(steps) > 0 {
		batch := &pgx.Batch{}
		for _, s := range steps {
			batch.Queue(`
				INSERT INTO workout_steps (
					workout_id, message_index, step_name, notes,
					duration_type, duration_value, target_type, target_value,
					custom_target_low, custom_target_high,
					intensity, exercise_category, exercise_name,
					exercise_weight_kg, weight_display_unit, equipment,
					secondary_target_type, secondary_target_value,
					secondary_custom_target_low, secondary_custom_target_high
				) VALUES (
					$1, $2, $3, $4,
					$5, $6, $7, $8,
					$9, $10,
					$11, $12, $13,
					$14, $15, $16,
					$17, $18,
					$19, $20
				)`,
				workoutID, s.MessageIndex, s.StepName, s.Notes,
				s.DurationType, s.DurationValue, s.TargetType, s.TargetValue,
				s.CustomTargetLow, s.CustomTargetHigh,
				s.Intensity, s.ExerciseCategory, s.ExerciseName,
				s.ExerciseWeightKg, s.WeightDisplayUnit, s.Equipment,
				s.SecondaryTargetType, s.SecondaryTargetValue,
				s.SecondaryCustomTargetLow, s.SecondaryCustomTargetHigh,
			)
		}

		br := db.Pool.SendBatch(ctx, batch)
		defer br.Close()

		for range steps {
			if _, err := br.Exec(); err != nil {
				return "", fmt.Errorf("insert workout step: %w", err)
			}
		}
	}

	return workoutID, nil
}

// GetWorkout reads the template, ordered steps and counted activity references
// in one account-bound, read-only snapshot. Results are returned only after commit.
func (db *DB) GetWorkout(ctx context.Context, workoutID, userID string) (*model.WorkoutRecord, []model.WorkoutStepRecord, []model.WorkoutActivityRef, error) {
	var workout *model.WorkoutRecord
	var steps []model.WorkoutStepRecord
	var activities []model.WorkoutActivityRef
	options := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	err := db.withRequestTxOptions(ctx, userID, options, "", func(tx pgx.Tx, accountID string) error {
		var err error
		workout, steps, activities, err = getWorkout(ctx, tx, workoutID, accountID)
		return err
	})
	if err != nil {
		return nil, nil, nil, err
	}
	return workout, steps, activities, nil
}

func getWorkout(ctx context.Context, q Querier, workoutID, userID string) (*model.WorkoutRecord, []model.WorkoutStepRecord, []model.WorkoutActivityRef, error) {
	var w model.WorkoutRecord
	err := q.QueryRow(ctx, `
		SELECT w.id, w.name, w.description, w.sport, w.sub_sport,
			capabilities, num_valid_steps, pool_length_m, pool_length_unit,
			COALESCE(w.source_hash, '')
		FROM public.workouts w
		WHERE w.id = $1 AND w.user_id = $2`,
		workoutID, userID,
	).Scan(
		&w.ID, &w.Name, &w.Description, &w.Sport, &w.SubSport,
		&w.Capabilities, &w.NumValidSteps, &w.PoolLengthM, &w.PoolLengthUnit,
		&w.SourceHash,
	)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("get workout: %w", err)
	}

	rows, err := q.Query(ctx, `
		SELECT message_index, step_name, notes,
			duration_type, duration_value, target_type, target_value,
			custom_target_low, custom_target_high,
			intensity, exercise_category, exercise_name,
			exercise_weight_kg, weight_display_unit, equipment,
			secondary_target_type, secondary_target_value,
			secondary_custom_target_low, secondary_custom_target_high
		FROM public.workout_steps
		WHERE workout_id = $1
		ORDER BY message_index`,
		workoutID,
	)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("get workout steps: %w", err)
	}
	defer rows.Close()

	var steps []model.WorkoutStepRecord
	for rows.Next() {
		var s model.WorkoutStepRecord
		if err := rows.Scan(
			&s.MessageIndex, &s.StepName, &s.Notes,
			&s.DurationType, &s.DurationValue, &s.TargetType, &s.TargetValue,
			&s.CustomTargetLow, &s.CustomTargetHigh,
			&s.Intensity, &s.ExerciseCategory, &s.ExerciseName,
			&s.ExerciseWeightKg, &s.WeightDisplayUnit, &s.Equipment,
			&s.SecondaryTargetType, &s.SecondaryTargetValue,
			&s.SecondaryCustomTargetLow, &s.SecondaryCustomTargetHigh,
		); err != nil {
			return nil, nil, nil, fmt.Errorf("scan workout step: %w", err)
		}
		steps = append(steps, s)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, nil, fmt.Errorf("get workout steps: %w", err)
	}
	if steps == nil {
		steps = []model.WorkoutStepRecord{}
	}

	activityTitleSQL := activitytitle.DisplayTitleSQLWithPublicSettings("a")
	actRows, err := q.Query(ctx, `
		WITH `+workoutOutingsSQL("$2")+`
		SELECT a.id,
		       `+activityTitleSQL+`,
		       a.started_at, a.sport_type, a.distance_m, a.elapsed_time_s
		FROM public.activities a
		WHERE a.user_id = $2
		  AND (a.id IN (SELECT outing_id FROM workout_outings WHERE workout_id = $1)) IS TRUE
		ORDER BY a.started_at DESC, a.id`,
		workoutID, userID,
	)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("get workout activities: %w", err)
	}
	defer actRows.Close()

	var activities []model.WorkoutActivityRef
	for actRows.Next() {
		var a model.WorkoutActivityRef
		if err := actRows.Scan(&a.ID, &a.Title, &a.StartedAt, &a.SportType, &a.DistanceM, &a.ElapsedTimeS); err != nil {
			return nil, nil, nil, fmt.Errorf("scan workout activity: %w", err)
		}
		activities = append(activities, a)
	}
	if err := actRows.Err(); err != nil {
		return nil, nil, nil, fmt.Errorf("get workout activities: %w", err)
	}
	if activities == nil {
		activities = []model.WorkoutActivityRef{}
	}

	return &w, steps, activities, nil
}

// workoutOutingsSQL returns the common table expressions, without WITH, that end
// with workout_outings: workout_id and outing_id of the outings that count in the
// totals and of which a contributing recording has the workout, once each. user is
// the parameter of the query with the id of the user.
//
// The recordings and their outings are combined without a join: in a request the
// planner expects a single row of either, right after a large import, and would
// compare all of them with each other.
func workoutOutingsSQL(user string) string {
	return contributionsSQL(CountingTotals, user) + `, workout_outings AS MATERIALIZED (
			SELECT DISTINCT workout_id, outing_id FROM (
				SELECT (array_agg(workout_id) FILTER (WHERE workout_id IS NOT NULL))[1] AS workout_id,
				       (array_agg(outing_id) FILTER (WHERE outing_id IS NOT NULL))[1] AS outing_id
				FROM (
					SELECT a.id, a.workout_id, NULL::uuid AS outing_id FROM public.activities a
					WHERE a.user_id = ` + user + ` AND a.workout_id IS NOT NULL
					UNION ALL
					SELECT activity_id, NULL, outing_id FROM contributions WHERE contributes
				) either GROUP BY id
			) recording
			WHERE workout_id IS NOT NULL AND outing_id IS NOT NULL
		)`
}

// ListWorkouts reads templates and the number of counted activities in the same snapshot.
func (db *DB) ListWorkouts(ctx context.Context, userID string, limit, offset int) ([]model.WorkoutRecord, error) {
	var result []model.WorkoutRecord
	options := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	err := db.withRequestTxOptions(ctx, userID, options, "", func(tx pgx.Tx, accountID string) error {
		var err error
		result, err = listWorkouts(ctx, tx, accountID, limit, offset)
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func listWorkouts(ctx context.Context, q Querier, userID string, limit, offset int) ([]model.WorkoutRecord, error) {
	rows, err := q.Query(ctx, `
		WITH `+workoutOutingsSQL("$1")+`, counts AS MATERIALIZED (
			SELECT workout_id, count(*) AS activity_count FROM workout_outings GROUP BY workout_id
		)
		SELECT w.id, w.name, w.description, w.sport, w.sub_sport,
			w.capabilities, w.num_valid_steps, w.pool_length_m, w.pool_length_unit,
			COALESCE(w.source_hash, ''),
			COALESCE(counts.activity_count, 0) AS activity_count
		FROM public.workouts w
		LEFT JOIN counts ON counts.workout_id = w.id
		WHERE w.user_id = $1
		ORDER BY w.created_at DESC, w.id
		LIMIT $2 OFFSET $3`,
		userID, limit, offset,
	)
	if err != nil {
		return nil, fmt.Errorf("list workouts: %w", err)
	}
	defer rows.Close()

	var result []model.WorkoutRecord
	for rows.Next() {
		var w model.WorkoutRecord
		if err := rows.Scan(
			&w.ID, &w.Name, &w.Description, &w.Sport, &w.SubSport,
			&w.Capabilities, &w.NumValidSteps, &w.PoolLengthM, &w.PoolLengthUnit,
			&w.SourceHash, &w.ActivityCount,
		); err != nil {
			return nil, fmt.Errorf("scan workout: %w", err)
		}
		result = append(result, w)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list workouts: %w", err)
	}
	if result == nil {
		result = []model.WorkoutRecord{}
	}
	return result, nil
}

func (db *DB) SetActivityWorkoutID(ctx context.Context, activityID, workoutID string) error {
	_, err := db.Pool.Exec(ctx, `UPDATE activities SET workout_id = $2 WHERE id = $1`, activityID, workoutID)
	if err != nil {
		return fmt.Errorf("set activity workout id: %w", err)
	}
	return nil
}
