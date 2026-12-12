package geo

// ServiceArea is the San Francisco demo service area: a closed polygon
// tracing the city's land boundary, lng/lat pairs in ring order. Vertices
// were hand-picked from the city's OpenStreetMap coastline, following the
// shoreline closely enough to exclude the bay and the ocean so random
// points land on streets, not water. Treasure Island and the Farallones
// are outside this ring.
var ServiceArea = [][2]float64{
	{-122.5147, 37.7084}, // Fort Funston, SW tip
	{-122.5107, 37.7400}, // Ocean Beach, south
	{-122.5107, 37.7600}, // Ocean Beach, Sunset
	{-122.5107, 37.7749}, // Golden Gate Park west end
	{-122.5095, 37.7860}, // Outer Richmond, approaching Lands End
	{-122.4950, 37.7920}, // Richmond, near Lincoln Park
	{-122.4800, 37.8010}, // Sea Cliff, approaching the Presidio
	{-122.4660, 37.8057}, // Presidio, Crissy Field shore
	{-122.4480, 37.8070}, // Marina Green
	{-122.4350, 37.8080}, // Fort Mason / Fisherman's Wharf
	{-122.4180, 37.8090}, // Fisherman's Wharf, east
	{-122.4060, 37.8110}, // Pier 39, shore margin
	{-122.3870, 37.7970}, // Embarcadero, Ferry Building area
	{-122.3860, 37.7780}, // Mission Bay / China Basin shore
	{-122.3820, 37.7595}, // Potrero / Dogpatch / Pier 70 shore
	{-122.3740, 37.7460}, // India Basin shore
	{-122.3630, 37.7290}, // Hunters Point / shipyard shore
	{-122.3720, 37.7220}, // Hunters Point, south
	{-122.3800, 37.7150}, // Candlestick Point shore
	{-122.3850, 37.7100}, // Candlestick, south
	{-122.4050, 37.7080}, // Bayview south edge
	{-122.4350, 37.7080}, // Visitacion Valley / county line
	{-122.4700, 37.7084}, // Daly City border, south central
	{-122.4950, 37.7084}, // Lake Merced south edge
	{-122.5147, 37.7084}, // back to start, Fort Funston
}
