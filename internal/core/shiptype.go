package core

// ShipTypeLabel converts an AIS ship-and-cargo type code (ITU-R M.1371) into a
// human-readable label. The code is operator-entered and unverified, so the
// label is descriptive rather than authoritative.
func ShipTypeLabel(code *int) string {
	if code == nil {
		return "Not reported"
	}
	return ShipTypeName(*code)
}

// ShipTypeName returns the label for one AIS ship type code.
func ShipTypeName(code int) string {
	if name, ok := shipTypes[code]; ok {
		return name
	}
	switch {
	case code >= 1 && code <= 19:
		return "Reserved"
	case code >= 100 && code <= 199:
		return "Reserved for regional use"
	case code >= 200 && code <= 255:
		return "Reserved for future use"
	default:
		return "Unknown"
	}
}

// ShipTypeGroup collapses the detailed code into a coarse category. The UI
// uses it for consistent marker colours and for filtering.
func ShipTypeGroup(code *int) string {
	if code == nil {
		return "unknown"
	}
	c := *code
	switch {
	case c == 30:
		return "fishing"
	case c == 31 || c == 32 || c == 52:
		return "tug"
	case c == 35:
		return "military"
	case c == 36 || c == 37:
		return "leisure"
	case c >= 60 && c <= 69:
		return "passenger"
	case c >= 70 && c <= 79:
		return "cargo"
	case c >= 80 && c <= 89:
		return "tanker"
	case c >= 1 && c <= 99:
		return "other"
	default:
		return "unknown"
	}
}

var shipTypes = map[int]string{
	0:  "Not available",
	20: "Wing-in-ground craft",
	21: "Wing-in-ground craft, hazard A",
	22: "Wing-in-ground craft, hazard B",
	23: "Wing-in-ground craft, hazard C",
	24: "Wing-in-ground craft, hazard D",
	25: "Wing-in-ground craft, reserved",
	26: "Wing-in-ground craft, reserved",
	27: "Wing-in-ground craft, reserved",
	28: "Wing-in-ground craft, reserved",
	29: "Wing-in-ground craft, no additional information",
	30: "Fishing",
	31: "Towing",
	32: "Towing, length of tow over 200 m or breadth over 25 m",
	33: "Dredging or underwater operations",
	34: "Diving operations",
	35: "Military operations",
	36: "Sailing",
	37: "Pleasure craft",
	38: "Reserved",
	39: "Reserved",
	40: "High-speed craft",
	41: "High-speed craft, hazard A",
	42: "High-speed craft, hazard B",
	43: "High-speed craft, hazard C",
	44: "High-speed craft, hazard D",
	45: "High-speed craft, reserved",
	46: "High-speed craft, reserved",
	47: "High-speed craft, reserved",
	48: "High-speed craft, reserved",
	49: "High-speed craft, no additional information",
	50: "Pilot vessel",
	51: "Search and rescue vessel",
	52: "Tug",
	53: "Port tender",
	54: "Anti-pollution equipment",
	55: "Law enforcement",
	56: "Local vessel",
	57: "Local vessel",
	58: "Medical transport",
	59: "Noncombatant ship (RR Resolution 18)",
	60: "Passenger ship",
	61: "Passenger ship, hazard A",
	62: "Passenger ship, hazard B",
	63: "Passenger ship, hazard C",
	64: "Passenger ship, hazard D",
	65: "Passenger ship, reserved",
	66: "Passenger ship, reserved",
	67: "Passenger ship, reserved",
	68: "Passenger ship, reserved",
	69: "Passenger ship, no additional information",
	70: "Cargo ship",
	71: "Cargo ship, hazard A",
	72: "Cargo ship, hazard B",
	73: "Cargo ship, hazard C",
	74: "Cargo ship, hazard D",
	75: "Cargo ship, reserved",
	76: "Cargo ship, reserved",
	77: "Cargo ship, reserved",
	78: "Cargo ship, reserved",
	79: "Cargo ship, no additional information",
	80: "Tanker",
	81: "Tanker, hazard A",
	82: "Tanker, hazard B",
	83: "Tanker, hazard C",
	84: "Tanker, hazard D",
	85: "Tanker, reserved",
	86: "Tanker, reserved",
	87: "Tanker, reserved",
	88: "Tanker, reserved",
	89: "Tanker, no additional information",
	90: "Other type",
	91: "Other type, hazard A",
	92: "Other type, hazard B",
	93: "Other type, hazard C",
	94: "Other type, hazard D",
	95: "Other type, reserved",
	96: "Other type, reserved",
	97: "Other type, reserved",
	98: "Other type, reserved",
	99: "Other type, no additional information",
}
