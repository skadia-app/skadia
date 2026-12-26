-- Run the actual import callbacks. Only the table writer and geometry
-- constructors are stand-ins. No import flags means all categories.
local rows
local function define_table()
    return {insert = function(_, row) rows[#rows + 1] = row end}
end
osm2pgsql = {
    define_table = define_table, define_area_table = define_table,
    define_way_table = define_table, define_relation_table = define_table,
}
local script = 'skadia-osm.lua'
assert(loadfile(script, 't', setmetatable({
    os = {getenv = function() return nil end},
}, {__index = _G})))()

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
for _, access in ipairs({'private', 'no', 'customers'}) do
    assert(check_way({amenity='parking', access=access}, 'parking').tags.access == access)
end
check_way({amenity='parking'}, 'parking')
local airfield = check_way({aeroway='aerodrome', ['aerodrome:type']='gliding'}, 'aerodrome')
assert(airfield.subtype == 'gliding')
check_way({aeroway='aerodrome', area='no'}, 'aerodrome')
local mixed = process(osm2pgsql.process_way, {aeroway='aerodrome', place='town', name='Zzfield'}, true)
assert(#mixed == 2 and mixed[1].category == 'aerodrome' and mixed[2].category == 'settlement')
