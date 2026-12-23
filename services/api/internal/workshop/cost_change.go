package workshop

func legacyCostKind(kind string) bool {
	return kind == GearTarget || kind == legacyComponent || kind == legacyEvent
}
