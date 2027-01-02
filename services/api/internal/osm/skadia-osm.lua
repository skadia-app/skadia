-- skadia-osm.lua — osm2pgsql Flex configuration
-- Phase 8c: Unified osm_pois, extended osm_ways, pistes/glaciers/wetlands

-- ============================================================
-- Table definitions
-- ============================================================

-- The merge scans the staging tables without needing spatial indexes.
-- It sorts ways by geometry after resolving duplicate IDs.
tables = {}

tables.pois = osm2pgsql.define_table({
    indexes = {},
    name = 'osm_pois',
    ids = { type = 'any', id_column = 'id' },
    columns = {
        { column = 'osm_id',   type = 'int8',     not_null = true },
        -- OSM object type: 'N' (node), 'W' (way), 'R' (relation). Node and way
        -- ids overlap, so (osm_type, osm_id) is the POI's OSM identity.
        { column = 'osm_type', type = 'text',     not_null = true },
        { column = 'name',     type = 'text' },
        { column = 'category', type = 'text',     not_null = true },
        { column = 'type',     type = 'text',     not_null = true },
        { column = 'subtype',  type = 'text' },
        { column = 'ele',      type = 'real' },
        { column = 'tags',     type = 'jsonb' },
        { column = 'geom',     type = 'geometry', projection = 4326, not_null = true },
    },
})

tables.ways = osm2pgsql.define_way_table('osm_ways', {
    { column = 'osm_id',           type = 'int8',    not_null = true },
    { column = 'name',             type = 'text' },
    { column = 'ref',              type = 'text' },
    { column = 'highway',          type = 'text',    not_null = true },
    { column = 'surface',          type = 'text' },
    { column = 'tracktype',        type = 'text' },
    { column = 'smoothness',       type = 'text' },
    { column = 'sac_scale',        type = 'text' },
    { column = 'mtb_scale',        type = 'text' },
    { column = 'mtb_scale_uphill', type = 'text' },
    { column = 'via_ferrata_scale',type = 'text' },
    { column = 'trail_visibility', type = 'text' },
    { column = 'width',            type = 'text' },
    { column = 'incline',          type = 'text' },
    { column = 'lanes',            type = 'int2' },
    { column = 'cycleway',         type = 'text' },
    { column = 'cycleway_left',    type = 'text' },
    { column = 'cycleway_right',   type = 'text' },
    { column = 'cycleway_both',    type = 'text' },
    { column = 'bicycle_road',     type = 'boolean' },
    { column = 'segregated',       type = 'boolean' },
    { column = 'sidewalk',         type = 'text' },
    { column = 'maxspeed',         type = 'text' },
    { column = 'motor_vehicle',    type = 'text' },
    { column = 'access',           type = 'text' },
    { column = 'foot',             type = 'text' },
    { column = 'bicycle',          type = 'text' },
    { column = 'horse',            type = 'text' },
    { column = 'ski',              type = 'text' },
    { column = 'oneway',           type = 'boolean' },
    { column = 'oneway_bicycle',   type = 'boolean' },
    { column = 'oneway_reverse',   type = 'boolean' },
    { column = 'bridge',           type = 'boolean' },
    { column = 'tunnel',           type = 'boolean' },
    { column = 'ford',             type = 'boolean' },
    { column = 'lit',              type = 'boolean' },
    { column = 'winter_service',   type = 'boolean' },
    { column = 'network',          type = 'text' },
    { column = 'operator',         type = 'text' },
    { column = 'tags',             type = 'jsonb' },
    { column = 'geom',             type = 'linestring', projection = 4326, not_null = true },
}, { indexes = {}, cluster = 'no' })

tables.lifts = osm2pgsql.define_way_table('osm_lifts', {
    { column = 'osm_id',    type = 'int8',    not_null = true },
    { column = 'name',      type = 'text' },
    { column = 'aerialway', type = 'text' },
    { column = 'geom',      type = 'linestring', projection = 4326, not_null = true },
}, { indexes = {} })

tables.waterways = osm2pgsql.define_way_table('osm_waterways', {
    { column = 'osm_id',    type = 'int8',    not_null = true },
    { column = 'name',      type = 'text' },
    { column = 'waterway',  type = 'text' },
    { column = 'geom',      type = 'linestring', projection = 4326, not_null = true },
}, { indexes = {} })

tables.pistes = osm2pgsql.define_way_table('osm_pistes', {
    { column = 'osm_id',     type = 'int8',    not_null = true },
    { column = 'name',       type = 'text' },
    { column = 'piste_type', type = 'text',    not_null = true },
    { column = 'difficulty', type = 'text' },
    { column = 'grooming',   type = 'text' },
    { column = 'lit',        type = 'boolean' },
    { column = 'tags',       type = 'jsonb' },
    { column = 'geom',       type = 'linestring', projection = 4326, not_null = true },
}, { indexes = {} })

tables.forests = osm2pgsql.define_area_table('osm_forests', {
    { column = 'osm_id',    type = 'int8',    not_null = true },
    { column = 'name',      type = 'text' },
    { column = 'landuse',   type = 'text' },
    { column = 'geom',      type = 'geometry', projection = 4326, not_null = true },
}, { indexes = {} })

tables.waters = osm2pgsql.define_area_table('osm_waters', {
    { column = 'osm_id',    type = 'int8',    not_null = true },
    { column = 'name',      type = 'text' },
    { column = 'water',     type = 'text' },
    { column = 'geom',      type = 'geometry', projection = 4326, not_null = true },
}, { indexes = {} })

tables.glaciers = osm2pgsql.define_area_table('osm_glaciers', {
    { column = 'osm_id',    type = 'int8',    not_null = true },
    { column = 'name',      type = 'text' },
    { column = 'geom',      type = 'geometry', projection = 4326, not_null = true },
}, { indexes = {} })

tables.wetlands = osm2pgsql.define_area_table('osm_wetlands', {
    { column = 'osm_id',       type = 'int8',    not_null = true },
    { column = 'name',         type = 'text' },
    { column = 'wetland_type', type = 'text' },
    { column = 'geom',         type = 'geometry', projection = 4326, not_null = true },
}, { indexes = {} })

tables.boundaries = osm2pgsql.define_area_table('osm_boundaries', {
    { column = 'osm_id',         type = 'int8',    not_null = true },
    { column = 'name',           type = 'text' },
    { column = 'boundary_type',  type = 'text' },
    { column = 'admin_level',    type = 'int4' },
    { column = 'protect_class',  type = 'text' },
    -- ISO 3166-1 alpha-2 code; only set on country boundaries (admin_level 2)
    { column = 'country_code',   type = 'text' },
    { column = 'geom',           type = 'geometry', projection = 4326, not_null = true },
}, { indexes = {} })

tables.routes = osm2pgsql.define_relation_table('osm_routes', {
    { column = 'osm_id',      type = 'int8',    not_null = true },
    { column = 'name',        type = 'text' },
    { column = 'ref',         type = 'text' },
    { column = 'route',       type = 'text',    not_null = true },
    { column = 'network',     type = 'text' },
    { column = 'operator',    type = 'text' },
    { column = 'colour',      type = 'text' },
    { column = 'osmc_symbol', type = 'text' },
    { column = 'distance',    type = 'real' },
    { column = 'ascent',      type = 'int4' },
    { column = 'descent',     type = 'int4' },
    { column = 'description', type = 'text' },
    { column = 'website',     type = 'text' },
    { column = 'tags',        type = 'jsonb' },
    { column = 'geom',        type = 'multilinestring', projection = 4326, not_null = true },
}, { indexes = {} })

-- One staging schema holds the members of a single region.
tables.route_members = osm2pgsql.define_table({
    indexes = {},
    name = 'osm_route_members',
    columns = {
        { column = 'route_osm_id', type = 'int8',  not_null = true },
        { column = 'way_osm_id',   type = 'int8',  not_null = true },
        { column = 'role',         type = 'text' },
        { column = 'source',       type = 'text',  not_null = true },
    },
})

tables.landuse = osm2pgsql.define_area_table('osm_landuse', {
    { column = 'osm_id',   type = 'int8',     not_null = true },
    { column = 'name',     type = 'text' },
    { column = 'landuse',  type = 'text',     not_null = true },
    { column = 'geom',     type = 'geometry', projection = 4326, not_null = true },
}, { indexes = {} })

tables.railways = osm2pgsql.define_way_table('osm_railways', {
    { column = 'osm_id',   type = 'int8',       not_null = true },
    { column = 'name',     type = 'text' },
    { column = 'railway',  type = 'text',       not_null = true },
    { column = 'geom',     type = 'linestring', projection = 4326, not_null = true },
}, { indexes = {} })

tables.piste_areas = osm2pgsql.define_area_table('osm_piste_areas', {
    { column = 'osm_id',     type = 'int8',     not_null = true },
    { column = 'name',       type = 'text' },
    { column = 'piste_type', type = 'text',     not_null = true },
    { column = 'difficulty', type = 'text' },
    { column = 'grooming',   type = 'text' },
    { column = 'lit',        type = 'boolean' },
    { column = 'tags',       type = 'jsonb' },
    { column = 'geom',       type = 'geometry', projection = 4326, not_null = true },
}, { indexes = {} })

-- ============================================================
-- Import flags (env vars)
-- ============================================================

local import_peaks         = os.getenv("SKADIA_IMPORT_PEAKS")         ~= nil
local import_passes        = os.getenv("SKADIA_IMPORT_PASSES")        ~= nil
local import_lifts         = os.getenv("SKADIA_IMPORT_LIFTS")         ~= nil
local import_settlements   = os.getenv("SKADIA_IMPORT_SETTLEMENTS")   ~= nil
local import_gastronomy    = os.getenv("SKADIA_IMPORT_GASTRONOMY")    ~= nil
local import_accommodation = os.getenv("SKADIA_IMPORT_ACCOMMODATION") ~= nil
local import_infrastructure= os.getenv("SKADIA_IMPORT_INFRASTRUCTURE")~= nil
local import_transport     = os.getenv("SKADIA_IMPORT_TRANSPORT")     ~= nil
local import_viewpoints    = os.getenv("SKADIA_IMPORT_VIEWPOINTS")    ~= nil
local import_shops         = os.getenv("SKADIA_IMPORT_SHOPS")         ~= nil
local import_sport         = os.getenv("SKADIA_IMPORT_SPORT")         ~= nil
local import_camping       = os.getenv("SKADIA_IMPORT_CAMPING")       ~= nil
local import_information   = os.getenv("SKADIA_IMPORT_INFORMATION")   ~= nil
local import_landmarks     = os.getenv("SKADIA_IMPORT_LANDMARKS")     ~= nil
local import_religion      = os.getenv("SKADIA_IMPORT_RELIGION")      ~= nil
local import_ways          = os.getenv("SKADIA_IMPORT_WAYS")          ~= nil
local import_waterways     = os.getenv("SKADIA_IMPORT_WATERWAYS")     ~= nil
local import_forests       = os.getenv("SKADIA_IMPORT_FORESTS")       ~= nil
local import_glaciers      = os.getenv("SKADIA_IMPORT_GLACIERS")      ~= nil
local import_wetlands      = os.getenv("SKADIA_IMPORT_WETLANDS")      ~= nil
local import_boundaries    = os.getenv("SKADIA_IMPORT_BOUNDARIES")    ~= nil
local import_pistes        = os.getenv("SKADIA_IMPORT_PISTES")        ~= nil
local import_ferries       = os.getenv("SKADIA_IMPORT_FERRIES")       ~= nil
local import_climbing      = os.getenv("SKADIA_IMPORT_CLIMBING")      ~= nil
local import_routes        = os.getenv("SKADIA_IMPORT_ROUTES")        ~= nil
-- Classes read by coverage and traffic estimation for ways and relations.
local landuse_types = {
    farmland=true, industrial=true, retail=true, commercial=true,
    quarry=true, residential=true, military=true, landfill=true
}
local import_landuse      = os.getenv("SKADIA_IMPORT_LANDUSE")      ~= nil
local import_railways     = os.getenv("SKADIA_IMPORT_RAILWAYS")     ~= nil
local import_wind_turbines = os.getenv("SKADIA_IMPORT_WIND_TURBINES") ~= nil

-- If NO flag is set → import everything (backward compat for shell scripts)
local import_all = not (import_peaks or import_passes or import_lifts or
    import_settlements or import_gastronomy or import_accommodation or
    import_infrastructure or import_transport or import_viewpoints or
    import_shops or import_sport or import_camping or import_information or
    import_landmarks or import_religion or import_ways or import_waterways or
    import_forests or import_glaciers or import_wetlands or
    import_boundaries or import_pistes or import_ferries or import_climbing or
    import_routes or import_landuse or import_railways or import_wind_turbines)

-- Shared by all callbacks. Only per-object results may be modified.
local feature_types = {
    place = {
        city=true, town=true, village=true, hamlet=true, suburb=true, neighbourhood=true,
        isolated_dwelling=true
    },
    gastronomy = {
        restaurant=true, cafe=true, pub=true, biergarten=true,
        fast_food=true, ice_cream=true, bar=true, food_court=true
    },
    accommodation = {hotel=true, hostel=true, motel=true, guest_house=true},
    shop = {
        supermarket=true, convenience=true, bakery=true, butcher=true,
        outdoor=true, sports=true, bicycle=true
    },
    leisure_sport = {
        fitness_station=true, sports_centre=true, swimming_pool=true,
        pitch=true, golf_course=true
    },
    information = {guidepost=true, board=true, map=true, office=true},
    barrier = {gate=true, lift_gate=true, cattle_grid=true, bollard=true, cycle_barrier=true},
    aerialway = {
        gondola=true, cable_car=true, chair_lift=true, mixed_lift=true, drag_lift=true,
        ["t-bar"]=true, ["j-bar"]=true, platter=true, rope_tow=true, magic_carpet=true,
        goods=true, zip_line=true
    },
    waterway = {river=true, stream=true, canal=true, drain=true},
    piste = {
        downhill=true, nordic=true, skitour=true, sled=true, hike=true, sleigh=true,
        ice_skate=true, snow_park=true, playground=true
    },
    wetland = {
        bog=true, marsh=true, swamp=true, fen=true, reedbed=true, wet_meadow=true,
        mangrove=true
    },
    railway = {rail=true, light_rail=true, narrow_gauge=true, subway=true},
}

local tag_keys = {
    country_code = {'ISO3166-1:alpha2', 'ISO3166-1'},
    aerodrome = {'iata', 'icao', 'operator', 'aerodrome:type'},
    summit_and_saddle = {'prominence', 'wikidata', 'wikipedia'},
    mountain_pass = {'ref', 'wikidata'},
    settlement = {'population', 'wikidata'},
    gastronomy = {'cuisine', 'outdoor_seating', 'opening_hours', 'wheelchair'},
    accommodation = {'rooms', 'stars', 'opening_hours'},
    hut = {'beds', 'opening_hours', 'phone', 'website'},
    drinking_water = {'seasonal', 'bottle', 'access', 'fee'},
    spring = {'drinking_water', 'seasonal'},
    toilets = {'access', 'fee', 'wheelchair'},
    bicycle_repair_station = {'tools', 'pump'},
    bicycle_parking = {'capacity', 'covered', 'access', 'bicycle_parking'},
    compressed_air = {'fee', 'access'},
    transport = {'network', 'operator', 'ref'},
    parking = {'capacity', 'fee', 'access'},
    tower = {'tower:type', 'access'},
    shop = {'opening_hours', 'wheelchair'},
    climbing = {'climbing:grade:uiaa', 'rock', 'fee'},
    leisure_sport = {'sport', 'access'},
    shooting_range = {'name', 'operator', 'sport'},
    camping = {'tents', 'fee', 'shower'},
    barrier = {'access', 'bicycle', 'foot', 'locked'},
    wind_turbine = {'height', 'rotor:diameter', 'operator', 'manufacturer'},
    way = {'name:de', 'name:en', 'alt_name', 'description', 'area'},
    via_ferrata = {'name:de', 'name:en', 'alt_name', 'description', 'climbing:grade:uiaa', 'operator'},
    ferry = {'name:de', 'name:en', 'alt_name', 'description', 'duration'},
    piste = {'ref', 'operator'},
    route = {
        'from', 'to', 'wikidata', 'wikipedia',
        'short_name', 'alt_name', 'roundtrip',
        'duration', 'difficulty',
    },
}

-- Kept for every way one can travel on. The routing tile build decides what
-- these tags mean (wayDetails in routing/graph/osm_details.go).
for _, keys in ipairs({tag_keys.way, tag_keys.via_ferrata, tag_keys.ferry}) do
    for _, key in ipairs({
        'motorroad', 'vehicle', 'mtb', 'mtb:scale:imba',
        'oneway:bicycle', 'oneway:mtb', 'oneway:foot',
    }) do
        table.insert(keys, key)
    end
end

-- ============================================================
-- Helper functions
-- ============================================================

local function parse_ele(s)
    if s == nil then return nil end
    return tonumber(s)
end

-- ISO 3166-1 alpha-2 code of a country boundary relation, or nil.
local function iso_country_code(tags)
    for _, key in ipairs(tag_keys.country_code) do
        local v = tags[key]
        if v and v:match('^[A-Za-z][A-Za-z]$') then
            return v:upper()
        end
    end
    return nil
end

local function build_tags(tags, keys)
    local result = {}
    local has_any = false
    for _, k in ipairs(keys) do
        if tags[k] ~= nil then
            result[k] = tags[k]
            has_any = true
        end
    end
    if has_any then return result else return nil end
end

-- ============================================================
-- Highway whitelist for osm_ways
-- ============================================================

local routable_highways = {
    path=true, footway=true, cycleway=true, track=true, bridleway=true,
    steps=true, pedestrian=true, living_street=true,
    residential=true, unclassified=true, service=true,
    tertiary=true, tertiary_link=true,
    secondary=true, secondary_link=true,
    primary=true, primary_link=true,
    trunk=true, trunk_link=true,
    motorway=true, motorway_link=true,
}

-- Roads for motor traffic only. A ferry that is part of one is none for walkers
-- and bikes.
local motor_roads = {motorway=true, motorway_link=true, trunk=true, trunk_link=true}

-- Areas to walk across. They come in with their outline, so that the ways
-- that end at a square stay connected.
local walkable_areas = {pedestrian=true, footway=true, path=true}

-- Traffic in a ring goes one way, also where no tag says so.
local ring_junctions = {roundabout=true, circular=true}

-- Other spellings of yes and no and of a one-way against the line.
local switch_keys = {'oneway', 'oneway:bicycle', 'oneway:mtb', 'oneway:foot', 'motorroad', 'bridge', 'tunnel'}
local switch_values = {['true']='yes', ['1']='yes', ['false']='no', ['0']='no', reverse='-1'}

local function normalize_switches(tags)
    for _, key in ipairs(switch_keys) do
        tags[key] = switch_values[tags[key]] or tags[key]
    end
end

-- Only mark ways whose entire set of tags is understood. Free text is
-- limited to descriptive fields. The router checks walking access before
-- considering an exception for a bike.
local function choices(words)
    local values = {}
    for value in words:gmatch('%S+') do values[value] = true end
    return values
end

local simple_access = choices('yes no permissive designated')
local direction = choices('yes no -1')
-- The graph retains the numbered grade with either modifier.
local mtb_grade = choices('0 0+ 1- 1 1+ 2- 2 2+ 3- 3 3+ 4- 4 4+ 5- 5 5+ 6- 6')
local yes_no = choices('yes no')
local only_no = choices('no')
local survey_dates = choices('check_date check_date:surface check_date:smoothness survey:date')
local path_fields = {
    highway=choices('path track footway bridleway cycleway'),
    -- Keep identifiers and provenance, but notes can explain a closure.
    name=true, source=true, ref=true,
    access=simple_access, vehicle=simple_access, foot=simple_access, bicycle=simple_access,
    oneway=direction, ['oneway:bicycle']=direction,
    -- Bans for individual motor vehicles and skis do not restrict bicycles.
    motor_vehicle=only_no, motorcar=only_no, motorcycle=only_no, snowmobile=only_no, ski=only_no,
    -- Simple rules for animals say nothing about ownership or bicycle access.
    horse=choices('yes no designated'), dog=choices('yes no leashed'),
    -- Lighting, lane separation and wheelchair access describe facilities.
    lit=yes_no, segregated=yes_no, wheelchair=choices('yes'),
    -- These materials and slope directions have known graph representations.
    surface=choices([[asphalt paved tarmac concrete cement concrete:plates concrete:lanes
                      paving_stones sett cobblestone brick compacted fine_gravel gravel
                      unpaved pebblestone dirt earth soil grass grass_paver ground sand woodchips]]),
    incline=choices('up down flat 0%'),
    tracktype=choices('grade1 grade2 grade3 grade4 grade5'),
    smoothness=choices('excellent good intermediate bad very_bad horrible very_horrible'),
    sac_scale=choices('hiking mountain_hiking demanding_mountain_hiking alpine_hiking demanding_alpine_hiking difficult_alpine_hiking'),
    ['mtb:scale']=mtb_grade, ['mtb:scale:uphill']=mtb_grade,
    trail_visibility=choices('excellent good intermediate bad horrible no'),
}

local function plain_ban_candidate(tags)
    if tags.access ~= 'no' and tags.bicycle ~= 'no' and tags.vehicle ~= 'no' then return false end
    for key, value in pairs(tags) do
        if key == 'width' then
            if not value:match('^%d+%.?%d*$') or tonumber(value) <= 0 then return false end
        elseif survey_dates[key] then
            -- A survey date records an observation, not an access schedule.
            if not value:match('^%d%d%d%d%-%d%d%-%d%d$') then return false end
        else
            local field = path_fields[key]
            if not field or (field ~= true and not field[value]) then return false end
        end
    end
    return true
end

-- Add who may use a way, and in which direction, to its row.
local function add_access(row, tags)
    local oneway = tags.oneway
    if oneway ~= 'yes' and oneway ~= 'no' and oneway ~= '-1' then
        oneway = ring_junctions[tags.junction] and 'yes'
    end
    if plain_ban_candidate(tags) then
        row.tags = row.tags or {}
        row.tags.ban_candidate = '1'
    end
    row.access         = tags.access
    row.foot           = tags.foot
    row.bicycle        = tags.bicycle
    row.horse          = tags.horse
    row.oneway         = oneway == 'yes'
    row.oneway_reverse = oneway == '-1'
    row.oneway_bicycle = tags['oneway:bicycle'] ~= 'no' and (row.oneway or row.oneway_reverse)
    return row
end

-- A bridge or tunnel can also name its kind, such as viaduct.
local function is_structure(value)
    return value ~= nil and value ~= 'no'
end

local function add_aerodrome(tags, results)
    if (import_all or import_transport) and tags.aeroway == 'aerodrome' then
        table.insert(results, {
            category = 'aerodrome',
            poi_type = 'aeroway',
            subtype = tags['aerodrome:type'] or 'unknown',
            extra_tags = build_tags(tags, tag_keys.aerodrome),
        })
    end
end

-- ============================================================
-- classify_poi: shared POI classification for nodes, ways, relations
-- Returns a list of match tables: { {category, poi_type, subtype, ele_val, extra_tags}, ... }
-- Returns empty table if no POI match.
--
-- Multi-Match-Strategie (spiegelt process_node-Verhalten):
-- peaks/passes/settlements/gastronomy → early return (exklusiv, max 1 Match)
-- Alle übrigen Kategorien → separate if-Blöcke, können mehrfach matchen
-- ============================================================

function classify_poi(tags, closed_way)
    local results = {}

    -- Closed ways have always contributed an airfield even when area=no
    -- or an exclusive POI category below suppresses other matches.
    if closed_way then
        add_aerodrome(tags, results)
        if tags.area == 'no' then return results end
    end

    -- Peaks (natural=peak/volcano) — no name required
    if (import_all or import_peaks) and
       (tags.natural == 'peak' or tags.natural == 'volcano') then
        table.insert(results, {
            category   = 'summit',
            poi_type   = 'natural',
            subtype    = tags.natural,
            ele_val    = parse_ele(tags.ele),
            extra_tags = build_tags(tags, tag_keys.summit_and_saddle),
        })
        return results  -- peaks are exclusive
    end

    -- Saddles (natural=saddle) are crossings, not summits: category 'pass'.
    -- They are imported with the summits (where they used to be) and with the
    -- passes. Checked before mountain_pass so a saddle that is also tagged as a
    -- mountain pass keeps its natural classification.
    if (import_all or import_peaks or import_passes) and tags.natural == 'saddle' then
        table.insert(results, {
            category   = 'pass',
            poi_type   = 'natural',
            subtype    = 'saddle',
            ele_val    = parse_ele(tags.ele),
            extra_tags = build_tags(tags, tag_keys.summit_and_saddle),
        })
        return results  -- passes are exclusive
    end

    -- Mountain Passes
    if (import_all or import_passes) and tags.mountain_pass == 'yes' then
        table.insert(results, {
            category   = 'pass',
            poi_type   = 'highway',
            subtype    = tags.highway or 'road',
            ele_val    = parse_ele(tags.ele),
            extra_tags = build_tags(tags, tag_keys.mountain_pass),
        })
        return results  -- passes are exclusive
    end

    -- Settlements
    if (import_all or import_settlements) then
        if tags.place and feature_types.place[tags.place] and tags.name then
            table.insert(results, {
                category   = 'settlement',
                poi_type   = 'place',
                subtype    = tags.place,
                ele_val    = parse_ele(tags.ele),
                extra_tags = build_tags(tags, tag_keys.settlement),
            })
            return results  -- settlements are exclusive
        end
    end

    -- Gastronomy (benötigt Name)
    if (import_all or import_gastronomy) then
        if tags.amenity and feature_types.gastronomy[tags.amenity] and tags.name then
            table.insert(results, {
                category   = 'gastronomy',
                poi_type   = 'amenity',
                subtype    = tags.amenity,
                extra_tags = build_tags(tags, tag_keys.gastronomy),
            })
            return results  -- gastronomy returns early
        end
    end

    -- Accommodation (Hotels benötigen Name, Hütten immer)
    if (import_all or import_accommodation) then
        if tags.tourism and feature_types.accommodation[tags.tourism] and tags.name then
            table.insert(results, {
                category   = 'accommodation',
                poi_type   = 'tourism',
                subtype    = tags.tourism,
                extra_tags = build_tags(tags, tag_keys.accommodation),
            })
        elseif tags.tourism == 'alpine_hut' or tags.tourism == 'wilderness_hut' then
            table.insert(results, {
                category   = 'accommodation',
                poi_type   = 'tourism',
                subtype    = tags.tourism,
                ele_val    = parse_ele(tags.ele),
                extra_tags = build_tags(tags, tag_keys.hut),
            })
        elseif tags.amenity == 'shelter' then
            table.insert(results, {
                category = 'shelter',
                poi_type = 'amenity',
                subtype  = tags.shelter_type or 'shelter',
            })
        end
    end

    -- Infrastructure: Trinkwasser, WC, Fahrradreparatur, Fahrradparken
    if (import_all or import_infrastructure) then
        if tags.amenity == 'drinking_water' then
            table.insert(results, {
                category = 'water_supply', poi_type = 'amenity', subtype = 'drinking_water',
                extra_tags = build_tags(tags, tag_keys.drinking_water),
            })
        elseif tags.natural == 'spring' then
            table.insert(results, {
                category = 'water_supply', poi_type = 'natural', subtype = 'spring',
                extra_tags = build_tags(tags, tag_keys.spring),
            })
        elseif tags.amenity == 'toilets' then
            table.insert(results, {
                category = 'infrastructure', poi_type = 'amenity', subtype = 'toilets',
                extra_tags = build_tags(tags, tag_keys.toilets),
            })
        elseif tags.amenity == 'bicycle_repair_station' then
            table.insert(results, {
                category = 'infrastructure', poi_type = 'amenity', subtype = 'bicycle_repair_station',
                extra_tags = build_tags(tags, tag_keys.bicycle_repair_station),
            })
        elseif tags.amenity == 'bicycle_parking' then
            table.insert(results, {
                category = 'infrastructure', poi_type = 'amenity', subtype = 'bicycle_parking',
                extra_tags = build_tags(tags, tag_keys.bicycle_parking),
            })
        elseif tags.amenity == 'compressed_air' then
            table.insert(results, {
                category = 'infrastructure', poi_type = 'amenity', subtype = 'compressed_air',
                extra_tags = build_tags(tags, tag_keys.compressed_air),
            })
        elseif tags.amenity == 'charging_station' then
            table.insert(results, {
                category = 'infrastructure', poi_type = 'amenity', subtype = 'charging_station',
            })
        end
    end

    -- Transport
    if (import_all or import_transport) then
        if (tags.highway == 'bus_stop' or tags.railway == 'station' or
            tags.railway == 'halt' or tags.railway == 'tram_stop' or
            tags.amenity == 'bus_station' or tags.amenity == 'ferry_terminal' or
            tags.aerialway == 'station') and tags.name then
            local subtype = tags.highway or tags.railway or tags.aerialway or tags.amenity
            local ptype = tags.highway and 'highway' or
                          (tags.railway and 'railway' or
                           (tags.aerialway and 'aerialway' or 'amenity'))
            table.insert(results, {
                category = 'transport', poi_type = ptype, subtype = subtype,
                extra_tags = build_tags(tags, tag_keys.transport),
            })
        end
    end

    if not closed_way then
        add_aerodrome(tags, results)
    end

    -- Parking
    if (import_all or import_infrastructure) then
        if tags.amenity == 'parking' then
            table.insert(results, {
                category = 'parking', poi_type = 'amenity', subtype = tags.parking or 'surface',
                extra_tags = build_tags(tags, tag_keys.parking),
            })
        end
    end

    -- Viewpoints + Towers
    if (import_all or import_viewpoints) then
        if tags.tourism == 'viewpoint' then
            table.insert(results, {
                category = 'viewpoint', poi_type = 'tourism', subtype = 'viewpoint',
            })
        elseif (tags.man_made == 'tower' and tags['tower:type'] == 'observation') or
               tags.man_made == 'observation_tower' then
            if tags.name then
                table.insert(results, {
                    category = 'viewpoint', poi_type = 'man_made', subtype = 'tower',
                    extra_tags = build_tags(tags, tag_keys.tower),
                })
            end
        end
    end

    -- Shops
    if (import_all or import_shops) then
        if tags.shop and feature_types.shop[tags.shop] and tags.name then
            table.insert(results, {
                category = 'shop', poi_type = 'shop', subtype = tags.shop,
                extra_tags = build_tags(tags, tag_keys.shop),
            })
        end
    end

    -- Sport & Klettern
    if (import_all or import_sport) then
        if tags.sport == 'climbing' and tags.name then
            table.insert(results, {
                category = 'sport', poi_type = 'sport', subtype = 'climbing',
                extra_tags = build_tags(tags, tag_keys.climbing),
            })
        elseif tags.leisure and feature_types.leisure_sport[tags.leisure] and tags.name then
            table.insert(results, {
                category = 'sport', poi_type = 'leisure', subtype = tags.leisure,
                extra_tags = build_tags(tags, tag_keys.leisure_sport),
            })
        end
    end

    -- Schießstände (Noise-Quelle, unter Sport)
    if (import_all or import_sport) then
        if tags.leisure == 'shooting_range' then
            table.insert(results, {
                category = 'shooting_range',
                poi_type = 'leisure',
                subtype  = 'shooting_range',
                extra_tags = build_tags(tags, tag_keys.shooting_range),
            })
        end
    end

    -- Camping, Feuerstellen, Picknick
    if (import_all or import_camping) then
        if (tags.tourism == 'camp_site' or tags.tourism == 'caravan_site') and tags.name then
            table.insert(results, {
                category = 'camping', poi_type = 'tourism', subtype = tags.tourism,
                extra_tags = build_tags(tags, tag_keys.camping),
            })
        elseif tags.amenity == 'bbq' or tags.leisure == 'firepit' then
            table.insert(results, {
                category = 'camping',
                poi_type = tags.amenity and 'amenity' or 'leisure',
                subtype  = tags.amenity or tags.leisure,
            })
        elseif tags.leisure == 'picnic_table' or tags.tourism == 'picnic_site' then
            table.insert(results, {
                category = 'camping',
                poi_type = tags.leisure and 'leisure' or 'tourism',
                subtype  = 'picnic',
            })
        end
    end

    -- Information
    if (import_all or import_information) then
        if tags.information and feature_types.information[tags.information] then
            table.insert(results, {
                category = 'information', poi_type = 'tourism', subtype = tags.information,
            })
        end
    end

    -- Landmarks
    if (import_all or import_landmarks) then
        if tags.waterway == 'waterfall' then
            table.insert(results, {
                category = 'landmark', poi_type = 'waterway', subtype = 'waterfall',
            })
        elseif tags.natural == 'hot_spring' then
            table.insert(results, {
                category = 'landmark', poi_type = 'natural', subtype = 'hot_spring',
            })
        elseif tags.man_made == 'cross' or tags.historic == 'wayside_cross' then
            table.insert(results, {
                category = 'landmark',
                poi_type = tags.man_made and 'man_made' or 'historic',
                subtype  = 'cross',
            })
        elseif tags.man_made == 'survey_point' then
            table.insert(results, {
                category = 'landmark', poi_type = 'man_made', subtype = 'survey_point',
                ele_val  = parse_ele(tags.ele),
            })
        elseif tags.historic and tags.historic ~= 'yes' and tags.name then
            table.insert(results, {
                category = 'landmark', poi_type = 'historic', subtype = tags.historic,
            })
        elseif tags.man_made == 'cairn' then
            table.insert(results, {
                category = 'landmark', poi_type = 'man_made', subtype = 'cairn',
            })
        elseif tags.natural == 'rock' and tags.name then
            table.insert(results, {
                category = 'landmark', poi_type = 'natural', subtype = 'rock',
            })
        elseif tags.natural == 'cave_entrance' then
            table.insert(results, {
                category = 'landmark', poi_type = 'natural', subtype = 'cave_entrance',
            })
        elseif tags.natural == 'beach' then
            table.insert(results, {
                category = 'landmark', poi_type = 'natural', subtype = 'beach',
            })
        elseif tags.leisure == 'swimming_area' then
            table.insert(results, {
                category = 'landmark', poi_type = 'leisure', subtype = 'swimming_area',
            })
        elseif tags.landuse == 'cemetery' and tags.name then
            table.insert(results, {
                category = 'landmark', poi_type = 'landuse', subtype = 'cemetery',
            })
        elseif tags.man_made == 'windmill' then
            table.insert(results, {
                category = 'landmark', poi_type = 'man_made', subtype = 'windmill',
            })
        end
    end

    -- Religion
    if (import_all or import_religion) then
        if tags.amenity == 'place_of_worship' or tags.building == 'chapel' or
           tags.historic == 'wayside_shrine' then
            if tags.name then
                table.insert(results, {
                    category = 'religious',
                    poi_type = tags.amenity and 'amenity' or (tags.building and 'building' or 'historic'),
                    subtype  = tags.religion or tags.amenity or 'shrine',
                })
            end
        end
    end

    -- Barrier
    if (import_all or import_infrastructure) then
        if tags.barrier and feature_types.barrier[tags.barrier] then
            table.insert(results, {
                category   = 'barrier', poi_type = 'barrier', subtype = tags.barrier,
                extra_tags = build_tags(tags, tag_keys.barrier),
            })
        end
    end

    -- Windkraftanlagen (eigene Kategorie, Noise-Quelle)
    if (import_all or import_wind_turbines) then
        if tags.power == 'generator' and tags['generator:source'] == 'wind' then
            table.insert(results, {
                category = 'wind_turbine',
                poi_type = 'power',
                subtype  = 'wind_turbine',
                extra_tags = build_tags(tags, tag_keys.wind_turbine),
            })
        end
    end

    return results
end

-- Insert all POI matches for a given OSM object.
-- osm_type is 'N', 'W' or 'R'; relation ids are stored negated in osm_id.
function insert_poi_matches(matches, osm_type, osm_id, name, geom)
    for _, m in ipairs(matches) do
        tables.pois:insert({
            osm_id   = osm_id,
            osm_type = osm_type,
            name     = name,
            category = m.category,
            type     = m.poi_type,
            subtype  = m.subtype,
            ele      = m.ele_val,
            tags     = m.extra_tags,
            geom     = geom,
        })
    end
end

-- ============================================================
-- process_node: POIs
-- ============================================================

function osm2pgsql.process_node(object)
    local matches = classify_poi(object.tags)
    if #matches > 0 then
        insert_poi_matches(matches, 'N', object.id, object.tags.name, object:as_point())
    end
end

-- ============================================================
-- process_way: Wege, Lifte, Gewässer, Pisten
-- ============================================================

function osm2pgsql.process_way(object)
    local tags = object.tags
    normalize_switches(tags)

    -- Wege (Routing-Netzwerk)
    if (import_all or import_ways) then
        local hw = tags.highway
        if hw and routable_highways[hw] and (tags.area ~= 'yes' or walkable_areas[hw]) then
            local lanes_val = nil
            if tags.lanes then
                local n = tonumber(tags.lanes)
                if n and n > 0 then lanes_val = math.floor(n) end
            end
            tables.ways:insert(add_access({
                osm_id            = object.id,
                name              = tags.name,
                ref               = tags.ref,
                highway           = hw,
                surface           = tags.surface,
                tracktype         = tags.tracktype,
                smoothness        = tags.smoothness,
                sac_scale         = tags.sac_scale,
                mtb_scale         = tags['mtb:scale'],
                mtb_scale_uphill  = tags['mtb:scale:uphill'],
                via_ferrata_scale = tags.via_ferrata_scale,
                trail_visibility  = tags.trail_visibility,
                width             = tags.width,
                incline           = tags.incline,
                lanes             = lanes_val,
                cycleway          = tags.cycleway,
                cycleway_left     = tags['cycleway:left'],
                cycleway_right    = tags['cycleway:right'],
                cycleway_both     = tags['cycleway:both'],
                bicycle_road      = (tags.bicycle_road == 'yes' or tags.cyclestreet == 'yes') or false,
                segregated        = (tags.segregated == 'yes') or false,
                sidewalk          = tags.sidewalk,
                maxspeed          = tags.maxspeed,
                motor_vehicle     = tags.motor_vehicle,
                ski               = tags.ski,
                bridge            = is_structure(tags.bridge),
                tunnel            = is_structure(tags.tunnel),
                ford              = (tags.ford == 'yes') or false,
                lit               = (tags.lit == 'yes') or false,
                winter_service    = (tags.winter_service == 'yes') or false,
                network           = tags.network,
                operator          = tags.operator,
                tags              = build_tags(tags, tag_keys.way),
                geom              = object:as_linestring(),
            }, tags))
        end
    end

    -- Kletterrouten & Via Ferrata (highway=via_ferrata auf Ways)
    -- TODO: Mehrteilige Via-Ferrata-Routen in OSM sind oft als Relationen (type=route,
    -- route=via_ferrata) modelliert. process_relation unterstützt das aktuell nicht.
    if (import_all or import_ways or import_climbing) then
        if tags.highway == 'via_ferrata' then
            tables.ways:insert(add_access({
                osm_id            = object.id,
                name              = tags.name,
                ref               = tags.ref,
                highway           = 'via_ferrata',
                surface           = tags.surface,
                via_ferrata_scale = tags.via_ferrata_scale,
                sac_scale         = tags.sac_scale,
                trail_visibility  = tags.trail_visibility,
                tags              = build_tags(tags, tag_keys.via_ferrata),
                geom              = object:as_linestring(),
            }, tags))
        end
    end

    -- Fährrouten (route=ferry auf Ways)
    -- TODO: Viele Fährlinien in OSM sind als Relationen (type=route, route=ferry) modelliert
    -- und werden hier nicht erfasst. process_relation unterstützt aktuell keine Fähr-Relationen.
    if (import_all or import_ferries) then
        local motor_road = tags.highway and (motor_roads[tags.highway] or tags.motorroad == 'yes')
        if tags.route == 'ferry' and not motor_road then
            tables.ways:insert(add_access({
                osm_id   = object.id,
                name     = tags.name,
                ref      = tags.ref,
                highway  = 'ferry',
                operator = tags.operator,
                motor_vehicle = tags.motor_vehicle,
                tags     = build_tags(tags, tag_keys.ferry),
                geom     = object:as_linestring(),
            }, tags))
        end
    end

    -- Lifte & Seilbahnen
    if (import_all or import_lifts) then
        if tags.aerialway and feature_types.aerialway[tags.aerialway] then
            tables.lifts:insert({
                osm_id    = object.id,
                name      = tags.name,
                aerialway = tags.aerialway,
                geom      = object:as_linestring(),
            })
        end
    end

    -- Gewässer (Flüsse, Bäche)
    if (import_all or import_waterways) then
        if tags.waterway and feature_types.waterway[tags.waterway] then
            tables.waterways:insert({
                osm_id   = object.id,
                name     = tags.name,
                waterway = tags.waterway,
                geom     = object:as_linestring(),
            })
        end
    end

    -- Skipisten
    if (import_all or import_pistes) then
        if tags['piste:type'] and feature_types.piste[tags['piste:type']] and not object.is_closed then
            tables.pistes:insert({
                osm_id     = object.id,
                name       = tags.name,
                piste_type = tags['piste:type'],
                difficulty = tags['piste:difficulty'],
                grooming   = tags['piste:grooming'],
                lit        = (tags.lit == 'yes') or false,
                tags       = build_tags(tags, tag_keys.piste),
                geom       = object:as_linestring(),
            })
        end
        -- Piste als Fläche (geschlossene Wege)
        if tags['piste:type'] and feature_types.piste[tags['piste:type']] and object.is_closed then
            tables.piste_areas:insert({
                osm_id     = object.id,
                name       = tags.name,
                piste_type = tags['piste:type'],
                difficulty = tags['piste:difficulty'],
                grooming   = tags['piste:grooming'],
                lit        = (tags.lit == 'yes') or false,
                tags       = build_tags(tags, tag_keys.piste),
                geom       = object:as_polygon(),
            })
        end
    end

    -- Wälder & Natur (Flächen als geschlossene Ways)
    if (import_all or import_forests) then
        if (tags.landuse == 'forest' or tags.landuse == 'wood' or tags.natural == 'wood') and
           object.is_closed then
            tables.forests:insert({
                osm_id  = object.id,
                name    = tags.name,
                landuse = tags.landuse or tags.natural,
                geom    = object:as_polygon(),
            })
        end
    end

    -- Seen & Gewässerflächen (geschlossene Ways)
    if (import_all or import_waterways) then
        if (tags.natural == 'water' or tags.landuse == 'reservoir' or tags.waterway == 'pond') and
           object.is_closed then
            tables.waters:insert({
                osm_id = object.id,
                name   = tags.name,
                water  = tags.water or tags.natural or 'water',
                geom   = object:as_polygon(),
            })
        end
    end

    -- Gletscher (geschlossene Ways)
    if (import_all or import_glaciers) then
        if tags.natural == 'glacier' and object.is_closed then
            tables.glaciers:insert({
                osm_id = object.id,
                name   = tags.name,
                geom   = object:as_polygon(),
            })
        end
    end

    -- Feuchtgebiete (geschlossene Ways)
    if (import_all or import_wetlands) then
        if tags.natural == 'wetland' and object.is_closed then
            tables.wetlands:insert({
                osm_id       = object.id,
                name         = tags.name,
                wetland_type = (tags.wetland and feature_types.wetland[tags.wetland]) and tags.wetland or nil,
                geom         = object:as_polygon(),
            })
        end
    end

    -- Closed ways can contribute POI outlines.
    if object.is_closed then
        local matches = classify_poi(tags, true)
        if #matches > 0 then
            insert_poi_matches(matches, 'W', object.id, object.tags.name, object:as_polygon())
        end
    end

    -- Landuse (geschlossene Wege → Polygone)
    if (import_all or import_landuse) then
        if tags.landuse and landuse_types[tags.landuse] and object.is_closed then
            tables.landuse:insert({
                osm_id  = object.id,
                name    = tags.name,
                landuse = tags.landuse,
                geom    = object:as_polygon(),
            })
        end
    end

    -- Railways
    if (import_all or import_railways) then
        if tags.railway and feature_types.railway[tags.railway] then
            tables.railways:insert({
                osm_id  = object.id,
                name    = tags.name,
                railway = tags.railway,
                geom    = object:as_linestring(),
            })
        end
    end
end

-- ============================================================
-- Helpers
-- ============================================================

local function parse_distance(s)
    -- OSM distance tags: "42", "42.5", "42 km", "42km"
    if s == nil then return nil end
    return tonumber(s:match("^%s*([%d%.]+)"))
end

local function parse_elevation_int(s)
    if s == nil then return nil end
    local n = tonumber(s:match("^%s*(%d+)"))
    if n then return math.floor(n) end
    return nil
end

local valid_route_types = {
    hiking=true, bicycle=true, mtb=true, foot=true,
    ski=true, running=true, ferry=true, via_ferrata=true,
    horse=true,
}

local nameless_routes = {bicycle=true, mtb=true}

-- ============================================================
-- process_relation: Grenzen, Flächen, Routen
-- ============================================================

function osm2pgsql.process_relation(object)
    local tags = object.tags

    -- Grenzen (administrative + Nationalparks + Schutzgebiete)
    if (import_all or import_boundaries) then
        if tags.type == 'boundary' and tags.boundary == 'administrative' then
            local level = tonumber(tags.admin_level)
            if level and level >= 2 and level <= 8 then
                local mp = object:as_multipolygon()
                if mp then
                    tables.boundaries:insert({
                        osm_id        = object.id,
                        name          = tags.name,
                        boundary_type = 'administrative',
                        admin_level   = level,
                        country_code  = (level == 2) and iso_country_code(tags) or nil,
                        geom          = mp,
                    })
                end
            end
        elseif tags.type == 'boundary' and
               (tags.boundary == 'national_park' or tags.boundary == 'protected_area') and
               tags.name then
            local mp = object:as_multipolygon()
            if mp then
                tables.boundaries:insert({
                    osm_id        = object.id,
                    name          = tags.name,
                    boundary_type = tags.boundary,
                    protect_class = tags.protect_class,
                    geom          = mp,
                })
            end
        end
    end

    -- Wälder als Relationen
    if (import_all or import_forests) then
        if tags.type == 'multipolygon' and
           (tags.landuse == 'forest' or tags.landuse == 'wood' or tags.natural == 'wood') then
            local mp = object:as_multipolygon()
            if mp then
                tables.forests:insert({
                    osm_id  = object.id,
                    name    = tags.name,
                    landuse = tags.landuse or tags.natural,
                    geom    = mp,
                })
            end
        end
    end

    -- Seen & Gewässer als Relationen
    if (import_all or import_waterways) then
        if tags.type == 'multipolygon' and
           (tags.natural == 'water' or tags.landuse == 'reservoir') then
            local mp = object:as_multipolygon()
            if mp then
                tables.waters:insert({
                    osm_id = object.id,
                    name   = tags.name,
                    water  = tags.water or tags.natural or 'water',
                    geom   = mp,
                })
            end
        end
    end

    -- Gletscher
    if (import_all or import_glaciers) then
        if tags.type == 'multipolygon' and tags.natural == 'glacier' then
            local mp = object:as_multipolygon()
            if mp then
                tables.glaciers:insert({
                    osm_id = object.id,
                    name   = tags.name,
                    geom   = mp,
                })
            end
        end
    end

    -- Feuchtgebiete
    if (import_all or import_wetlands) then
        if tags.type == 'multipolygon' and tags.natural == 'wetland' then
            local mp = object:as_multipolygon()
            if mp then
                tables.wetlands:insert({
                    osm_id       = object.id,
                    name         = tags.name,
                    wetland_type = tags.wetland,
                    geom         = mp,
                })
            end
        end
    end

    -- Landuse als Multipolygon
    if (import_all or import_landuse) then
        if tags.type == 'multipolygon' and tags.landuse and landuse_types[tags.landuse] then
            local mp = object:as_multipolygon()
            if mp then
                tables.landuse:insert({
                    osm_id  = object.id,
                    name    = tags.name,
                    landuse = tags.landuse,
                    geom    = mp,
                })
            end
        end
    end

    -- Pisten als Relationen
    if (import_all or import_pistes) then
        if tags.type == 'multipolygon' and tags['piste:type'] and feature_types.piste[tags['piste:type']] then
            local mp = object:as_multipolygon()
            if mp then
                tables.piste_areas:insert({
                    osm_id     = object.id,
                    name       = tags.name,
                    piste_type = tags['piste:type'],
                    difficulty = tags['piste:difficulty'],
                    grooming   = tags['piste:grooming'],
                    lit        = (tags.lit == 'yes') or false,
                    tags       = build_tags(tags, tag_keys.piste),
                    geom       = mp,
                })
            end
        end
    end

    -- Benannte Routen-Relationen (Wanderwege, Radrouten, MTB, Ski, Fähren, Via Ferrata)
    if (import_all or import_routes) then
        if tags.type == 'route' then
            local route_type = tags.route
            if route_type and valid_route_types[route_type] then
                -- Nameless relations only repeat the geometry of other routes.
                -- For bikes they are signposted links between named ones, which
                -- the routing tiles need. Searches leave them out, they have no
                -- name to find.
                if tags.name or tags.ref or nameless_routes[route_type] then
                    local ml = object:as_multilinestring()
                    if ml then
                        tables.routes:insert({
                            osm_id      = object.id,
                            name        = tags.name,
                            ref         = tags.ref,
                            route       = route_type,
                            network     = tags.network,
                            operator    = tags.operator,
                            colour      = tags.colour,
                            osmc_symbol = tags['osmc:symbol'],
                            distance    = parse_distance(tags.distance),
                            ascent      = parse_elevation_int(tags.ascent),
                            descent     = parse_elevation_int(tags.descent),
                            description = tags.description,
                            website     = tags.website,
                            tags        = build_tags(tags, tag_keys.route),
                            geom        = ml,
                        })
                        -- Extract member way IDs into junction table
                        for _, member in ipairs(object.members) do
                            if member.type == 'w' then
                                tables.route_members:insert({
                                    route_osm_id = object.id,
                                    way_osm_id   = member.ref,
                                    role         = member.role,
                                    source       = 'relation',
                                })
                            end
                        end
                    end
                end
            end
        end
    end

    -- POIs als Multipolygon-Relationen (Campingplätze, Sportanlagen, Kirchen-Komplexe)
    if object.tags.type == 'multipolygon' then
        local matches = classify_poi(object.tags)
        if #matches > 0 then
            local mp = object:as_multipolygon()
            if mp then  -- nil bei broken Relations (fehlende Members)
                insert_poi_matches(matches, 'R', -object.id, object.tags.name, mp)
            end
        end
    end
end
