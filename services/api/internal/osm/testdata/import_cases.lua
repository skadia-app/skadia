-- Run the actual import callbacks. Only the table writer and geometry
-- constructors are stand-ins. No import flags means all categories.
local rows, targets
local function define_table(name, columns, options)
    if type(name) == 'table' then
        options, name = name, name.name
    end
    assert(options and options.indexes and next(options.indexes) == nil,
           name .. ': staging tables need no indexes')
    assert((options.cluster == 'no') == (name == 'osm_ways'),
           name .. ': only ways are sorted during the merge')
    return {insert = function(_, row)
        rows[#rows + 1] = row
        if targets then targets[name] = true end
    end}
end
osm2pgsql = {
    define_table = define_table, define_area_table = define_table,
    define_way_table = define_table, define_relation_table = define_table,
}
local script = 'skadia-osm.lua'
local function load_importer(flag)
    local function getenv(key)
        if key == flag then return '1' end
    end
    assert(loadfile(script, 't', setmetatable({os = {getenv = getenv}}, {__index = _G})))()
end
load_importer()

local function process(callback, tags, closed)
    rows = {}
    callback({
        id = 1, tags = tags, is_closed = closed, members = {{type='w', ref=2}},
        as_point = function() return 'point' end,
        as_polygon = function() return 'polygon' end,
        as_multipolygon = function() return 'multipolygon' end,
        as_linestring = function() return 'line' end,
        as_multilinestring = function() return 'multiline' end,
    })
    return rows
end

local function check_way(tags, category)
    local matches = process(osm2pgsql.process_way, tags, true)
    assert(#matches == 1, category .. ': expected one row, got ' .. #matches)
    local row = matches[1]
    assert(row.osm_type == 'W' and row.geom == 'polygon' and row.category == category)
    return row
end

check_way({amenity='restaurant', name='Zzfork'}, 'gastronomy')
assert(#process(osm2pgsql.process_node, {landuse='cemetery', name='Zzgarden'}) == 1)
for _, access in ipairs({'private', 'no', 'customers'}) do
    assert(check_way({amenity='parking', access=access}, 'parking').tags.access == access)
end
check_way({amenity='parking'}, 'parking')
local airfield = check_way({aeroway='aerodrome', ['aerodrome:type']='gliding'}, 'aerodrome')
assert(airfield.subtype == 'gliding')
check_way({aeroway='aerodrome', area='no'}, 'aerodrome')
local mixed = process(osm2pgsql.process_way, {aeroway='aerodrome', place='town', name='Zzfield'}, true)
assert(#mixed == 2 and mixed[1].category == 'aerodrome' and mixed[2].category == 'settlement')

local function check_road(tags, want)
    local matches = process(osm2pgsql.process_way, tags, true)
    assert(#matches == 1 and matches[1].geom == 'line', 'expected one road')
    for key, value in pairs(want) do
        assert(matches[1][key] == value, key .. ': got ' .. tostring(matches[1][key]))
    end
    return matches[1]
end

-- Traffic in a ring goes one way, unless a tag of its own says otherwise.
for _, junction in ipairs({'roundabout', 'circular'}) do
    check_road({highway='tertiary', junction=junction}, {oneway=true, oneway_bicycle=true, oneway_reverse=false})
    check_road({highway='tertiary', junction=junction, oneway='no'}, {oneway=false, oneway_bicycle=false})
    check_road({highway='tertiary', junction=junction, oneway='-1'}, {oneway=false, oneway_bicycle=true, oneway_reverse=true})
    check_road({highway='tertiary', junction=junction, ['oneway:bicycle']='no'}, {oneway=true, oneway_bicycle=false})
end
check_road({highway='tertiary', junction='yes'}, {oneway=false, oneway_bicycle=false})
check_road({highway='tertiary', junction='roundabout', oneway='unclear'}, {oneway=true})
check_road({highway='tertiary', oneway='reversible'}, {oneway=false, oneway_bicycle=false, oneway_reverse=false})

-- The tags that make an object a way of the given kind.
local function way(kind, tags)
    tags[kind == 'ferry' and 'route' or 'highway'] = kind
    return tags
end

-- Other spellings mean the same, on every kind of way.
for _, highway in ipairs({'path', 'via_ferrata', 'ferry'}) do
    for yes, no in pairs({yes='no', ['true']='false', ['1']='0'}) do
        check_road(way(highway, {oneway=yes, ['oneway:bicycle']=no}),
                   {oneway=true, oneway_bicycle=false, oneway_reverse=false})
        check_road(way(highway, {oneway=no}), {oneway=false, oneway_bicycle=false})
        local row = check_road(way(highway, {motorroad=yes, ['oneway:foot']=yes, ['oneway:mtb']='reverse'}), {})
        assert(row.tags.motorroad == 'yes' and row.tags['oneway:foot'] == 'yes' and row.tags['oneway:mtb'] == '-1')
    end
    check_road(way(highway, {oneway='reverse'}), {oneway=false, oneway_bicycle=true, oneway_reverse=true})
    check_road(way(highway, {access='private', foot='yes', bicycle='no', horse='no'}),
               {access='private', foot='yes', bicycle='no', horse='no'})
end

-- A ferry may also be a road, but not one for motor traffic only.
for _, tags in ipairs({{}, {highway='service'}, {highway='primary', motorroad='no'}, {motorroad='yes'}}) do
    tags.route = 'ferry'
    local matches = process(osm2pgsql.process_way, tags, true)
    assert(matches[#matches].highway == 'ferry', 'the ferry is missing')
end
for _, tags in ipairs({{highway='motorway'}, {highway='motorway_link'}, {highway='trunk'}, {highway='trunk_link'},
                       {highway='primary', motorroad='yes'}, {highway='primary', motorroad='1'}}) do
    tags.route = 'ferry'
    assert(check_road(tags, {}).highway == tags.highway, 'a road for motor traffic is no ferry')
end

-- A route tag may also appear on a way that looks like a path. Neither
-- copy of a ferry nor a path with an uncertain direction may be released.
for _, row in ipairs(process(osm2pgsql.process_way, {highway='path', route='ferry', bicycle='no'})) do
    assert(not (row.tags and row.tags.ban_candidate))
end
for _, key in ipairs({'oneway', 'oneway:bicycle', 'oneway:vehicle', 'vehicle:backward'}) do
    local row = check_road({highway='path', access='no', [key]='unclear'}, {})
    assert(not (row.tags and row.tags.ban_candidate))
end

-- Descriptive details may accompany a ban. Always check the values too.
local described = {
    highway='path', bicycle='no', horse='no', motor_vehicle='no', motorcar='no',
    motorcycle='no', ski='no', snowmobile='no', dog='leashed', lit='yes',
    segregated='no', wheelchair='yes', surface='unpaved', incline='up',
    ['mtb:scale']='1+', ['mtb:scale:uphill']='2-', check_date='2024-01-02',
    ['check_date:surface']='2024-01-03',
}
local candidate = check_road(described, {})
assert(candidate.tags and candidate.tags.ban_candidate == '1', 'expected a simple ban')
for key, value in pairs({
    note='reason', description='reason', operator='group', ownership='private',
    access='customers', foot='destination', vehicle='customers',
    horse='private', motor_vehicle='private', motorcar='private', motorcycle='private',
    lit='limited', segregated='unknown', incline='steep', ['mtb:scale']='1+;unknown',
    check_date='sometimes', ['access:conditional']='no @ (winter)', bridge='yes',
    ['check_date:construction']='2024-01-01', informal='yes',
}) do
    local row = check_road({highway='track', bicycle='no', [key]=value}, {})
    assert(not (row.tags and row.tags.ban_candidate), key)
end

local plain = {highway='track', vehicle='no', width='2.5', surface='gravel'}
assert(check_road(plain, {}).tags.ban_candidate == '1')
load_importer('SKADIA_IMPORT_WAYS')
assert(check_road(plain, {}).tags.ban_candidate == '1')
load_importer()

-- Bridges and tunnels may name their kind.
check_road({highway='path', bridge='viaduct'}, {bridge=true, tunnel=false})
check_road({highway='path', tunnel='building_passage'}, {bridge=false, tunnel=true})
for _, no in ipairs({'no', 'false', '0'}) do
    check_road({highway='path', bridge=no, tunnel=no}, {bridge=false, tunnel=false})
end

-- Squares come in with their outline, other areas do not.
for highway, count in pairs({pedestrian=1, footway=1, path=1, service=0, track=0}) do
    local matches = process(osm2pgsql.process_way, {highway=highway, area='yes'}, true)
    assert(#matches == count, highway .. ' area: got ' .. #matches)
    assert(count == 0 or matches[1].geom == 'line')
end

-- The routing tiles read these tags by name.
for _, key in ipairs({'motorroad', 'vehicle', 'mtb', 'mtb:scale:imba', 'oneway:bicycle', 'oneway:mtb', 'oneway:foot'}) do
    for _, highway in ipairs({'path', 'via_ferrata', 'ferry'}) do
        local row = check_road(way(highway, {[key]='value'}), {highway=highway})
        assert(row.tags[key] == 'value', key .. ' is lost')
    end
end

-- Nameless routes count for bikes only.
for route, count in pairs({bicycle=1, mtb=1, hiking=0, foot=0, ferry=0}) do
    local matches = process(osm2pgsql.process_relation, {type='route', route=route})
    local routes = 0
    for _, row in ipairs(matches) do if row.route == route then routes = routes + 1 end end
    assert(routes == count, route .. ' without a name: got ' .. routes)
end

-- Derive the inputs from the importer, never from the filter. Probe every
-- tag access with both forms of classifier values: string literals and
-- bare keys in sets (e.g. restaurant=true). Keep only objects for which
-- the real callback inserted a row. A new Lua-only value must reach the
-- filter test without anyone also adding it to a fixture.
local file = assert(io.open(script))
local source = file:read('a'):gsub('%-%-[^\n]*', '')
file:close()
local keys, values = {}, {synthetic=true}
for key in source:gmatch('tags%.([%w_]+)') do keys[key] = true end
for key in source:gmatch([=[tags%[['"]([^'"]+)['"]%]]=]) do keys[key] = true end
for _, value in source:gmatch("(['\"])([^'\"\n]+)%1") do values[value] = true end
for value in source:gmatch('([%w_]+)%s*=%s*true') do values[value] = true end

local function sorted(set)
    local list = {}
    for k in pairs(set) do list[#list + 1] = k end
    table.sort(list)
    return list
end
local function opl(text)
    return text:gsub('[%% ,=@]', function(c) return string.format('%%%x%%', c:byte()) end)
end

-- Derive compound predicates from the same source. Test every combination
-- of literal comparisons in one condition, including alternatives for
-- a tag. Do not rely on an unrelated tag to carry a single-tag rule.
local relation_types, compounds = {}, {}
local normalized = source:gsub([=[tags%[['"]([^'"]+)['"]%]]=], 'tags.%1')
for condition in normalized:gmatch('if%s+(.-)%f[%a]then%f[%A]') do
    local choices = {}
    for key, value in condition:gmatch([=[tags%.([%w_:]+)%s*==%s*['"]([^'"]+)['"]]=]) do
        if key == 'type' then
            relation_types[value] = true
        else
            choices[key] = choices[key] or {}
            choices[key][value] = true
        end
    end
    if #sorted(choices) > 1 then compounds[#compounds + 1] = choices end
end
assert(next(relation_types), 'no relation types found')

local tag_keys, tag_values = sorted(keys), sorted(values)
local accepted = arg[1] == '--tables' and {}
local id = 0
local function emit(kind, callback, closed, relation_type)
    local before = id
    local geometry = ({n='x1 y2', w=closed and 'Nn1,n2,n3,n1' or 'Nn1,n2', r='Mw1@outer'})[kind]
    local function probe(input)
        local tags = {name='Synthetic', admin_level='6', type=relation_type}
        for key, value in pairs(input) do tags[key] = value end
        if #process(callback, tags, closed) == 0 then return end
        id = id + 1
        if accepted then
            accepted[id] = {kind=kind, tags=tags, closed=closed}
            return
        end
        local fields = {}
        for _, k in ipairs(sorted(tags)) do fields[#fields + 1] = opl(k) .. '=' .. opl(tags[k]) end
        print(kind .. id .. ' v1 T' .. table.concat(fields, ',') .. ' ' .. geometry)
    end
    for _, key in ipairs(tag_keys) do
        for _, value in ipairs(tag_values) do probe({[key]=value}) end
    end
    for _, choices in ipairs(compounds) do
        local names, tags = sorted(choices), {}
        local function vary(i, count)
            local key = names[i]
            if not key then
                if count >= 2 then probe(tags) end -- single tags were probed above
                return
            end
            -- For A or (B and C), probe B and C without A as well.
            tags[key] = nil
            vary(i + 1, count)
            for _, value in ipairs(sorted(choices[key])) do
                tags[key] = value
                vary(i + 1, count + 1)
            end
        end
        vary(1, 0)
    end
    assert(id > before, 'no accepted cases for ' .. (relation_type or kind))
end

emit('n', osm2pgsql.process_node)
emit('w', osm2pgsql.process_way, false)
emit('w', osm2pgsql.process_way, true)
for _, relation_type in ipairs(sorted(relation_types)) do
    emit('r', osm2pgsql.process_relation, false, relation_type)
end

-- Replay the same accepted inputs with each pipeline switch in isolation.
if accepted then
    for i = 2, #arg do
        load_importer(arg[i])
        targets = {}
        local callbacks = {n=osm2pgsql.process_node, w=osm2pgsql.process_way, r=osm2pgsql.process_relation}
        for _, case in ipairs(accepted) do
            process(callbacks[case.kind], case.tags, case.closed)
        end
        print(table.concat(sorted(targets), ' '))
    end
end
