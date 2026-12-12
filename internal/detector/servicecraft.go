package detector

import "ais-scope/internal/core"

// ServiceCraftHarbourM is the radius of a harbour approach for service craft.
// Pilot boarding grounds and tug rendezvous points in the Gulf of Finland lie
// up to about 15 km off the port, so pair findings involving a service craft
// that close are routine work, not a meeting or a collision.
const ServiceCraftHarbourM = 15000.0

// ServiceCraft reports whether an AIS ship type is a pilot vessel (50), SAR
// vessel (51), tug (52), port tender (53), anti-pollution vessel (54) or law
// enforcement vessel (55).
func ServiceCraft(shipType *int) bool {
	return shipType != nil && *shipType >= 50 && *shipType <= 55
}

// serviceCraftPair reports whether either vessel of a pair is service craft
// according to the supplied metadata.
func serviceCraftPair(vessels map[int64]core.Vessel, pair [2]int64) bool {
	for _, mmsi := range pair {
		if v, ok := vessels[mmsi]; ok && ServiceCraft(v.ShipType) {
			return true
		}
	}
	return false
}
