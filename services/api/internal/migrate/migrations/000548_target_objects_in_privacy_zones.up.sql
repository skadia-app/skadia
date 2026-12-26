-- Places and regions that others can see and that lie in an active privacy zone
-- of their owner become private, as after a change of the zone. What cannot be
-- checked counts as inside. Each account with such objects gets one
-- notification with their number.
DO $$
DECLARE
    v_user_id uuid;
    v_area geometry;
    v_area_known boolean;
    v_table text;
    v_object record;
    v_inside boolean;
    v_ids uuid[];
    v_count integer;
    v_params jsonb;
BEGIN
    FOR v_user_id IN
        SELECT DISTINCT z.user_id
        FROM user_privacy_zones z
        WHERE z.is_active
        ORDER BY z.user_id
    LOOP
        BEGIN
            v_area := skadia_privacy_zones_geom(v_user_id);
            v_area_known := true;
        EXCEPTION
            WHEN data_exception OR internal_error THEN
                v_area_known := false;
        END;
        v_count := 0;
        FOREACH v_table IN ARRAY ARRAY['target_places', 'target_regions'] LOOP
            v_ids := '{}';
            FOR v_object IN EXECUTE format(
                'SELECT id, geom FROM %I
                 WHERE owner_user_id = $1 AND lifecycle_owner_kind = ''user'' AND archived_at IS NULL AND visibility <> ''private''
                 ORDER BY id FOR UPDATE', v_table) USING v_user_id
            LOOP
                BEGIN
                    v_inside := NOT v_area_known OR skadia_shape_touches(v_object.geom, NULL, v_area);
                EXCEPTION
                    WHEN data_exception OR internal_error THEN
                        v_inside := true;
                END;
                IF v_inside THEN
                    v_ids := v_ids || v_object.id;
                END IF;
            END LOOP;
            CONTINUE WHEN cardinality(v_ids) = 0;
            EXECUTE format(
                'UPDATE %I SET visibility = ''private'', access_scope_id = NULL, updated_at = NOW() WHERE id = ANY($1)', v_table)
            USING v_ids;
            UPDATE target_object_search_projection
            SET visibility = 'private', access_scope_id = NULL, updated_at = NOW()
            WHERE object_kind = CASE v_table WHEN 'target_places' THEN 'place' ELSE 'region' END
              AND object_id = ANY(v_ids);
            v_count := v_count + cardinality(v_ids);
        END LOOP;
        CONTINUE WHEN v_count = 0;
        v_params := jsonb_build_object('count', v_count);
        INSERT INTO notifications (user_id, category, title, body, data)
        VALUES (
            v_user_id, 'privacy', 'Places and areas are private now',
            'Places and areas in a private zone that are no longer shown to others: ' || v_count,
            jsonb_build_object(
                'key', 'notifications.privacy.targetObjectsHidden',
                'message_key', 'notifications.privacy.targetObjectsHidden',
                'params', v_params,
                'message_params', v_params)
        );
    END LOOP;
END
$$;
