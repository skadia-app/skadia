package main

// bbox is west, south, east, north in degrees.
type bbox [4]float64

// legacy is an entry of the region list that shipped before the catalogue
// was generated from the upstream index. Its id, German label and bbox stay
// as they were, so installed areas keep their values. The size hints are the
// only ones the catalogue has; an entry that no longer exists upstream keeps
// its last one.
type legacy struct {
	ID     string
	Label  string // German label, used as the catalogue label
	SizeMB int    // size hint in MiB: source file size on 2026-12-30, rounded up
	BBox   bbox   // hand-written bbox; replaces the one derived from the polygon
	// Target is the generated id of the upstream entry the id points to when
	// it differs from ID (a renamed upstream entry). The target id itself is
	// then not offered.
	Target string
	// Class and ISO replace the classified values when set.
	Class string
	ISO   []string
	// Missing describes an entry that no longer exists upstream. It stays in
	// the catalogue with its old values and no polygon.
	Missing *missing
}

// missing holds the values of an entry that no longer exists upstream.
type missing struct {
	Name   string
	Parent string
	Class  string
	ISO    []string
	URL    string // last known download URL
}

// oldBase is the download host of the entries that no longer exist upstream.
const oldBase = "https://download.geofabrik.de/"

// legacyRegions lists the 97 entries of the former hand-written region list
// in their former order. The catalogue lists them first, in this order.
var legacyRegions = []legacy{
	{ID: "germany", Label: "Deutschland", SizeMB: 4686, BBox: bbox{5.87, 47.27, 15.04, 55.06}},
	{ID: "austria", Label: "Österreich", SizeMB: 782, BBox: bbox{9.53, 46.37, 17.16, 49.02}},
	{ID: "switzerland", Label: "Schweiz", SizeMB: 529, BBox: bbox{5.96, 45.82, 10.49, 47.81}},
	{ID: "liechtenstein", Label: "Liechtenstein", SizeMB: 4, BBox: bbox{9.47, 47.05, 9.64, 47.27}},
	{ID: "france", Label: "Frankreich", SizeMB: 4906, BBox: bbox{-5.14, 41.36, 9.56, 51.09}},
	{ID: "andorra", Label: "Andorra", SizeMB: 4, BBox: bbox{1.41, 42.43, 1.79, 42.66}},
	{ID: "monaco", Label: "Monaco", SizeMB: 1, BBox: bbox{7.41, 43.72, 7.44, 43.75}},
	{ID: "spain", Label: "Spanien", SizeMB: 1447, BBox: bbox{-18.17, 27.64, 4.33, 43.79}},
	{ID: "portugal", Label: "Portugal", SizeMB: 413, BBox: bbox{-31.27, 32.40, -6.19, 42.15}},
	{ID: "italy", Label: "Italien", SizeMB: 2162, BBox: bbox{6.63, 35.49, 18.52, 47.09}},
	{ID: "san-marino", Label: "San Marino", SizeMB: 1, BBox: bbox{12.40, 43.89, 12.52, 43.99},
		Missing: &missing{Name: "San Marino", Parent: "europe", Class: classCountry, ISO: []string{"SM"}, URL: oldBase + "europe/san-marino-latest.osm.pbf"}},
	{ID: "great-britain", Label: "Großbritannien", SizeMB: 2120, BBox: bbox{-8.65, 49.86, 1.77, 60.86}},
	{ID: "ireland", Label: "Irland", SizeMB: 403, BBox: bbox{-10.48, 51.42, -5.99, 55.38}, Target: "ireland-and-northern-ireland"},
	{ID: "isle-of-man", Label: "Isle of Man", SizeMB: 6, BBox: bbox{-4.79, 54.06, -4.31, 54.42}},
	{ID: "netherlands", Label: "Niederlande", SizeMB: 1354, BBox: bbox{3.36, 50.75, 7.21, 53.47}},
	{ID: "belgium", Label: "Belgien", SizeMB: 670, BBox: bbox{2.54, 49.50, 6.41, 51.50}},
	{ID: "luxembourg", Label: "Luxemburg", SizeMB: 46, BBox: bbox{5.73, 49.45, 6.53, 50.18}},
	{ID: "norway", Label: "Norwegen", SizeMB: 1319, BBox: bbox{4.65, 57.96, 31.07, 71.19}},
	{ID: "sweden", Label: "Schweden", SizeMB: 1073, BBox: bbox{11.11, 55.34, 24.17, 69.06}},
	{ID: "denmark", Label: "Dänemark", SizeMB: 477, BBox: bbox{8.08, 54.57, 15.16, 57.75}},
	{ID: "finland", Label: "Finnland", SizeMB: 747, BBox: bbox{20.55, 59.81, 31.59, 70.09}},
	{ID: "iceland", Label: "Island", SizeMB: 63, BBox: bbox{-24.55, 63.39, -13.50, 66.54}},
	{ID: "faroe-islands", Label: "Färöer", SizeMB: 8, BBox: bbox{-7.42, 61.39, -6.26, 62.40}},
	{ID: "poland", Label: "Polen", SizeMB: 2037, BBox: bbox{14.12, 49.00, 24.15, 54.84}},
	{ID: "czech-republic", Label: "Tschechien", SizeMB: 914, BBox: bbox{12.09, 48.55, 18.86, 51.06}},
	{ID: "slovakia", Label: "Slowakei", SizeMB: 335, BBox: bbox{16.84, 47.73, 22.57, 49.61}},
	{ID: "hungary", Label: "Ungarn", SizeMB: 319, BBox: bbox{16.11, 45.74, 22.90, 48.58}},
	{ID: "romania", Label: "Rumänien", SizeMB: 322, BBox: bbox{20.26, 43.62, 29.69, 48.27}},
	{ID: "ukraine", Label: "Ukraine", SizeMB: 849, BBox: bbox{22.14, 44.39, 40.23, 52.38}},
	{ID: "belarus", Label: "Belarus", SizeMB: 338, BBox: bbox{23.18, 51.26, 32.77, 56.17}},
	{ID: "moldova", Label: "Moldau", SizeMB: 98, BBox: bbox{26.62, 45.47, 30.16, 48.49}},
	{ID: "estonia", Label: "Estland", SizeMB: 120, BBox: bbox{21.76, 57.52, 28.21, 59.69}},
	{ID: "latvia", Label: "Lettland", SizeMB: 136, BBox: bbox{20.97, 55.67, 28.24, 58.09}},
	{ID: "lithuania", Label: "Litauen", SizeMB: 215, BBox: bbox{20.93, 53.90, 26.84, 56.45}},
	{ID: "slovenia", Label: "Slowenien", SizeMB: 302, BBox: bbox{13.38, 45.42, 16.61, 46.88}},
	{ID: "croatia", Label: "Kroatien", SizeMB: 194, BBox: bbox{13.49, 42.39, 19.43, 46.55}},
	{ID: "bosnia-herzegovina", Label: "Bosnien-Herzegowina", SizeMB: 157, BBox: bbox{15.72, 42.56, 19.62, 45.28}},
	{ID: "serbia", Label: "Serbien", SizeMB: 235, BBox: bbox{18.83, 42.23, 23.01, 46.19}},
	{ID: "montenegro", Label: "Montenegro", SizeMB: 34, BBox: bbox{18.43, 41.85, 20.36, 43.56}},
	{ID: "kosovo", Label: "Kosovo", SizeMB: 30, BBox: bbox{20.01, 41.86, 21.79, 43.27}},
	{ID: "north-macedonia", Label: "Nordmazedonien", SizeMB: 29, BBox: bbox{20.46, 40.85, 23.04, 42.36}, Target: "macedonia"},
	{ID: "albania", Label: "Albanien", SizeMB: 53, BBox: bbox{19.26, 39.64, 21.06, 42.66}},
	{ID: "bulgaria", Label: "Bulgarien", SizeMB: 173, BBox: bbox{22.36, 41.24, 28.61, 44.22}},
	{ID: "greece", Label: "Griechenland", SizeMB: 329, BBox: bbox{19.37, 34.80, 29.65, 41.75}},
	{ID: "turkey", Label: "Türkei", SizeMB: 629, BBox: bbox{25.67, 35.82, 44.79, 42.11}},
	{ID: "cyprus", Label: "Zypern", SizeMB: 37, BBox: bbox{32.27, 34.57, 34.60, 35.71}},
	{ID: "malta", Label: "Malta", SizeMB: 9, BBox: bbox{14.18, 35.81, 14.57, 36.08}},
	{ID: "russia", Label: "Russland", SizeMB: 4051, BBox: bbox{27.31, 41.19, 180, 81.86}},
	{ID: "europe", Label: "Europa gesamt", SizeMB: 34176, BBox: bbox{-31.27, 27.64, 44.79, 71.19}},
	{ID: "japan", Label: "Japan", SizeMB: 2484, BBox: bbox{122.93, 24.05, 153.99, 45.52}},
	{ID: "south-korea", Label: "Südkorea", SizeMB: 284, BBox: bbox{124.61, 33.11, 131.87, 38.62}},
	{ID: "china", Label: "China", SizeMB: 1603, BBox: bbox{73.50, 18.16, 134.77, 53.56}},
	{ID: "taiwan", Label: "Taiwan", SizeMB: 325, BBox: bbox{119.53, 21.90, 122.01, 25.30}},
	{ID: "mongolia", Label: "Mongolei", SizeMB: 60, BBox: bbox{87.75, 41.58, 119.93, 52.15}},
	{ID: "india", Label: "Indien", SizeMB: 1647, BBox: bbox{68.11, 6.75, 97.40, 35.50}},
	{ID: "nepal", Label: "Nepal", SizeMB: 397, BBox: bbox{80.06, 26.35, 88.20, 30.45}},
	{ID: "pakistan", Label: "Pakistan", SizeMB: 153, BBox: bbox{60.87, 23.69, 77.84, 37.08}},
	{ID: "sri-lanka", Label: "Sri Lanka", SizeMB: 139, BBox: bbox{79.65, 5.92, 81.88, 9.84}},
	{ID: "bangladesh", Label: "Bangladesch", SizeMB: 340, BBox: bbox{88.01, 20.74, 92.67, 26.63}},
	{ID: "afghanistan", Label: "Afghanistan", SizeMB: 108, BBox: bbox{60.50, 29.38, 74.89, 38.49}},
	{ID: "central-asia", Label: "Zentralasien", SizeMB: 600, BBox: bbox{46.49, 35.14, 87.32, 55.44},
		Missing: &missing{Name: "Central Asia", Parent: "asia", Class: classCollection, URL: oldBase + "asia/central-asia-latest.osm.pbf"}},
	{ID: "southeast-asia", Label: "Südostasien", SizeMB: 3539, BBox: bbox{92.19, -11.01, 141.02, 28.55}, Target: "sea"},
	{ID: "philippines", Label: "Philippinen", SizeMB: 590, BBox: bbox{116.93, 4.59, 126.60, 21.12}},
	{ID: "iran", Label: "Iran", SizeMB: 221, BBox: bbox{44.03, 25.06, 63.32, 39.78}},
	{ID: "iraq", Label: "Irak", SizeMB: 90, BBox: bbox{38.79, 29.06, 48.56, 37.38}},
	{ID: "syria", Label: "Syrien", SizeMB: 82, BBox: bbox{35.73, 32.31, 42.38, 37.32}},
	{ID: "lebanon", Label: "Libanon", SizeMB: 51, BBox: bbox{35.10, 33.05, 36.62, 34.69}},
	{ID: "jordan", Label: "Jordanien", SizeMB: 31, BBox: bbox{34.96, 29.19, 39.30, 33.38}},
	{ID: "israel-and-palestine", Label: "Israel & Palästina", SizeMB: 118, BBox: bbox{34.27, 29.49, 35.90, 33.29}},
	{ID: "gcc-states", Label: "Golfstaaten", SizeMB: 248, BBox: bbox{39.00, 16.37, 59.84, 32.16}},
	{ID: "yemen", Label: "Jemen", SizeMB: 42, BBox: bbox{42.55, 12.11, 54.53, 19.00}},
	{ID: "us-northeast", Label: "USA Nordost", SizeMB: 1738, BBox: bbox{-80.52, 38.79, -66.95, 47.46}},
	{ID: "us-south", Label: "USA Süd", SizeMB: 3997, BBox: bbox{-106.65, 24.52, -75.46, 39.47}},
	{ID: "us-midwest", Label: "USA Mitte", SizeMB: 2449, BBox: bbox{-104.06, 36.99, -80.52, 49.38}},
	{ID: "us-west", Label: "USA West", SizeMB: 3298, BBox: bbox{-124.73, 31.33, -102.04, 49.00}},
	{ID: "us-alaska", Label: "Alaska", SizeMB: 138, BBox: bbox{-179.15, 51.21, -129.98, 71.39}},
	{ID: "canada", Label: "Kanada", SizeMB: 6173, BBox: bbox{-141.00, 41.68, -52.65, 83.11}},
	{ID: "mexico", Label: "Mexiko", SizeMB: 622, BBox: bbox{-118.60, 14.53, -86.70, 32.72}},
	{ID: "central-america", Label: "Zentralamerika", SizeMB: 763, BBox: bbox{-92.23, 7.22, -77.16, 18.50}},
	{ID: "brazil", Label: "Brasilien", SizeMB: 2029, BBox: bbox{-73.99, -33.75, -34.79, 5.27}},
	{ID: "argentina", Label: "Argentinien", SizeMB: 421, BBox: bbox{-73.56, -55.06, -53.64, -21.78}},
	{ID: "chile", Label: "Chile", SizeMB: 339, BBox: bbox{-109.45, -55.98, -66.42, -17.50}},
	{ID: "peru", Label: "Peru", SizeMB: 249, BBox: bbox{-81.33, -18.35, -68.65, -0.04}},
	{ID: "colombia", Label: "Kolumbien", SizeMB: 322, BBox: bbox{-81.73, -4.23, -66.87, 13.39}},
	{ID: "bolivia", Label: "Bolivien", SizeMB: 169, BBox: bbox{-69.64, -22.90, -57.45, -9.68}},
	{ID: "ecuador", Label: "Ecuador", SizeMB: 121, BBox: bbox{-92.01, -5.01, -75.19, 1.68}},
	{ID: "venezuela", Label: "Venezuela", SizeMB: 124, BBox: bbox{-73.38, 0.65, -59.80, 12.20}},
	{ID: "morocco", Label: "Marokko", SizeMB: 235, BBox: bbox{-17.02, 21.42, -1.01, 35.93}},
	{ID: "egypt", Label: "Ägypten", SizeMB: 172, BBox: bbox{24.70, 22.00, 36.90, 31.67}},
	{ID: "kenya", Label: "Kenia", SizeMB: 338, BBox: bbox{33.91, -4.68, 41.90, 5.51}},
	{ID: "tanzania", Label: "Tansania", SizeMB: 675, BBox: bbox{29.33, -11.75, 40.44, -0.99}},
	{ID: "ethiopia", Label: "Äthiopien", SizeMB: 135, BBox: bbox{32.99, 3.40, 47.99, 14.89}},
	{ID: "south-africa", Label: "Südafrika", SizeMB: 528, BBox: bbox{16.45, -34.84, 32.89, -22.13}, Target: "south-africa-and-lesotho", Class: classCountry, ISO: []string{"ZA"}},
	{ID: "east-africa", Label: "Ostafrika (Gesamt)", SizeMB: 700, BBox: bbox{24.98, -26.87, 51.42, 22.23},
		Missing: &missing{Name: "East Africa", Parent: "africa", Class: classCollection, URL: oldBase + "africa/east-africa-latest.osm.pbf"}},
	{ID: "north-africa", Label: "Nordafrika (Gesamt)", SizeMB: 600, BBox: bbox{-17.54, 15.00, 36.90, 37.34},
		Missing: &missing{Name: "North Africa", Parent: "africa", Class: classCollection, URL: oldBase + "africa/north-africa-latest.osm.pbf"}},
	{ID: "australia", Label: "Australien", SizeMB: 941, BBox: bbox{112.92, -43.74, 153.64, -10.06}},
	{ID: "new-zealand", Label: "Neuseeland", SizeMB: 391, BBox: bbox{166.43, -47.29, 178.58, -34.39}},
}
