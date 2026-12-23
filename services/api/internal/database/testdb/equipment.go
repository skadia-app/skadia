package testdb

import (
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// LegacyEquipment names the rows SeedLegacyEquipment inserts. Every label
// is unique within the account, so rows can be compared across accounts.
type LegacyEquipment map[string]string

var equipmentLabel = regexp.MustCompile(`\{\w+\}`)

// SeedLegacyEquipment records equipment the way it was kept before the
// workshop history: two bikes and a pair of shoes with nested parts, swaps,
// services, a chain rotation, documents, setups and activities, together
// with values older versions accepted (a negative total, an unknown
// currency, a period that ends before it starts, a retired part without a
// date). It uses only columns that exist without the workshop tables, so
// the same data can be inserted before and after an upgrade.
func SeedLegacyEquipment(t testing.TB, pool *pgxpool.Pool, owner string) LegacyEquipment {
	t.Helper()
	ids := LegacyEquipment{}
	// {name} stands for the row's ID and {} stays as it is.
	exec := func(query string) {
		t.Helper()
		query = equipmentLabel.ReplaceAllStringFunc(query, func(label string) string {
			name := strings.Trim(label, "{}")
			if ids[name] == "" {
				ids[name] = uuid.NewString()
			}
			return "'" + ids[name] + "'"
		})
		if _, err := pool.Exec(t.Context(), strings.ReplaceAll(query, "$1", "'"+owner+"'")); err != nil {
			t.Fatalf("seed equipment: %v\n%s", err, query)
		}
	}
	exec(`INSERT INTO gear(id,user_id,name,type,sub_type,scope,brand,model,status,is_retired,retired_at,purchase_date,purchase_price,currency,weight_g,
   total_distance_m,total_moving_time_s,total_time_s,total_elevation_gain_m,total_elevation_loss_m,total_activities,notes,attributes)
 VALUES
 ({tour},$1,'Tour','bike','road','bike','Nordwind','T1','active',false,NULL,'2024-01-10',1899.50,'EUR',8900,
   150000,18000,19800,1500,1500,3,'Long rides','{"bike.speeds":12,"bike.drivetrain_type":"chain_derailleur"}'::jsonb),
 ({commuter},$1,'Commuter','bike','city','bike','Nordwind','C2','stored',false,NULL,'2023-05-02',650,'Euro',NULL,
   -20,3600,3700,80,80,1,NULL,'{}'),
 ({shoes},$1,'Trail shoes','shoes',NULL,'shoes',NULL,NULL,'retired',true,'2025-02-01',NULL,NULL,NULL,NULL,
   10000,3600,3700,200,200,1,NULL,'{}')`)
	exec(`INSERT INTO gear_components(id,gear_id,parent_component_id,name,type,type_key,brand,status,is_retired,installed_at,removed_at,
   purchase_price,purchase_date,weight_g,serial_number,total_distance_m,total_moving_time_s,total_time_s,total_elevation_gain_m,total_elevation_loss_m,total_activities,notes)
 VALUES
 ({wheel},{tour},NULL,'Rear wheel','wheel','bike.wheel','Kreis','active',false,'2024-01-10 08:00+00',NULL,240,'2024-01-10',900,'W-1',150000,18000,19800,1500,1500,3,NULL),
 ({tire},{tour},{wheel},'Rear tire','tire','bike.tire','Kreis','active',false,'2024-01-10 08:00+00',NULL,45.90,'2024-01-09',280,NULL,150000,18000,19800,1500,1500,3,NULL),
 ({chainA},{tour},NULL,'Chain A','chain','bike.chain',NULL,'active',false,'2024-01-10 08:00+00',NULL,30,'2024-01-10',250,NULL,100000,12000,13200,1000,1000,2,'Waxed'),
 ({chainB},{tour},NULL,'Chain B','chain','bike.chain',NULL,'stored',false,'2024-06-01 08:00+00',NULL,30,'2024-05-20',250,NULL,50000,6000,6600,500,500,1,NULL),
 ({cassetteOld},{tour},NULL,'Cassette old','cassette','bike.cassette',NULL,'retired',true,'2024-01-10 08:00+00','2024-07-01 08:00+00',80,'2024-01-10',NULL,NULL,100000,12000,13200,1000,1000,2,NULL),
 ({cassetteNew},{tour},NULL,'Cassette new','cassette','bike.cassette',NULL,'active',false,'2024-07-01 08:00+00',NULL,85,'2024-06-28',NULL,NULL,50000,6000,6600,500,500,1,NULL),
 ({saddle},{commuter},NULL,'Saddle','saddle','bike.saddle',NULL,'active',false,'2024-08-01 08:00+00',NULL,NULL,NULL,NULL,NULL,-5,0,0,0,0,0,'Moved from the tour bike'),
 ({mudguard},{commuter},NULL,'Mudguard','mudguard',NULL,NULL,'retired',true,NULL,NULL,12,NULL,NULL,NULL,0,0,0,0,0,0,NULL)`)
	exec(`INSERT INTO component_assignments(component_id,gear_id,installed_at,removed_at,distance_m,moving_time_s,time_s,elevation_gain_m,elevation_loss_m,activities_count,notes)
 VALUES
 ({saddle},{tour},'2024-01-10 08:00+00','2024-08-01 08:00+00',100000,12000,13200,1000,1000,2,'First bike'),
 ({mudguard},{commuter},'2024-03-02 08:00+00','2024-03-01 08:00+00',0,0,0,0,0,0,'Dates swapped')`)
	exec(`INSERT INTO gear_component_swap_events(user_id,gear_id,slot_key,retired_component_id,new_component_id,swap_date,swap_reason)
 VALUES ($1,{tour},'cassette',{cassetteOld},{cassetteNew},'2024-07-01 08:00+00','worn')`)
	exec(`INSERT INTO gear_service_intervals(id,component_id,name,interval_type,interval_value,metric_key,is_recurring,last_service_at,last_service_distance_m,last_service_metric_value)
 VALUES
 ({waxInterval},{chainA},'Wax','distance',300000,'distance_m',true,'2024-05-01 08:00+00',50000,50000),
 ({sealantInterval},{tire},'Sealant','time',180,'elapsed_days',true,'2024-01-10 08:00+00',NULL,NULL)`)
	exec(`INSERT INTO gear_service_events(id,component_id,interval_id,performed_at,distance_at_m,description,cost,notes)
 VALUES
 ({wax},{chainA},{waxInterval},'2024-05-01 08:00+00',50000,'Waxed the chain',4.50,NULL),
 ({trueing},{wheel},NULL,'2024-06-15 08:00+00',NULL,'Trued the wheel',25,'Workshop in town')`)
	exec(`INSERT INTO chain_rotation_groups(id,user_id,gear_id,name,swap_interval_km,swap_interval_metric_key,swap_interval_value)
 VALUES ({rotation},$1,{tour},'Chains',500,'distance_m',500000)`)
	exec(`INSERT INTO chain_rotation_members(group_id,component_id,position,is_active,total_distance_m,total_elevation_gain_m,total_elevation_loss_m,total_moving_time_s,total_time_s,total_activities,last_swapped_at)
 VALUES
 ({rotation},{chainA},0,true,100000,1000,1000,12000,13200,2,'2024-06-20 08:00+00'),
 ({rotation},{chainB},1,false,50000,500,500,6000,6600,1,'2024-06-01 08:00+00')`)
	exec(`INSERT INTO gear_documents(id,user_id,gear_id,component_id,service_event_id,doc_type,title,original_filename,content_type,file_size_bytes,document_date,document_amount,document_currency,processing_status)
 VALUES
 ({billBike},$1,{tour},NULL,NULL,'invoice','Bike','Bike invoice','application/pdf',1000,'2024-01-10',1899.50,'EUR','processed'),
 ({billCassette},$1,NULL,{cassetteNew},NULL,'receipt','Cassette','Cassette receipt','application/pdf',1100,'2024-06-28',85,'EUR','processed'),
 ({billTrueing},$1,NULL,NULL,{trueing},'receipt','Wheel','Wheel receipt','application/pdf',1200,'2024-06-15',25,'???','processed'),
 ({manual},$1,{commuter},NULL,NULL,'manual','Manual','Commuter manual','application/pdf',1300,NULL,NULL,NULL,'idle')`)
	exec(`UPDATE gear SET source_document_id={billBike} WHERE id={tour}`)
	exec(`INSERT INTO bike_setups(gear_id,name,intended_use,rider_weight_kg,tires,is_active) VALUES({tour},'Summer','road',70,'{"rear_bar":5.5}'::jsonb,true)`)
	exec(`INSERT INTO gear_schema_definitions(user_id,type_key,definition) VALUES($1,'bike.road','{"ExtraAttributes":[{"key":"user.bell","labelDe":"Bell","valueType":"string"}],"ExtraAttrKeys":["user.bell"]}'::jsonb)`)
	exec(`INSERT INTO activities(id,user_id,title,sport_type,started_at,ended_at,distance_m,moving_time_s,elapsed_time_s,elevation_gain_m,elevation_loss_m,is_group_secondary,visibility,is_manual_entry)
 VALUES
 ({spring},$1,'Spring ride','cycling','2024-04-01 08:00+00','2024-04-01 09:50+00',50000,6000,6600,500,500,false,'private',false),
 ({summer},$1,'Summer ride','cycling','2024-06-10 08:00+00','2024-06-10 09:50+00',50000,6000,6600,500,500,false,'private',false),
 ({autumn},$1,'Autumn ride','cycling','2024-09-01 08:00+00','2024-09-01 09:50+00',50000,6000,6600,500,500,false,'private',false),
 ({errand},$1,'Errand','cycling','2024-09-05 08:00+00','2024-09-05 09:02+00',15000,3600,3700,80,80,false,'private',false),
 ({trail},$1,'Trail run','running','2024-10-01 08:00+00','2024-10-01 09:02+00',10000,3600,3700,200,200,false,'private',false)`)
	exec(`INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source)
 VALUES ($1,{spring},{tour},'primary','user'),($1,{summer},{tour},'primary','user'),($1,{autumn},{tour},'primary','rule'),
 ($1,{errand},{commuter},'primary','user'),($1,{trail},{shoes},'primary','user')`)
	return ids
}
