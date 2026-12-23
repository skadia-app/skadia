package gear

func (s GearSchema) optionSet(key string) (OptionSet, bool) {
	for _, os := range s.OptionSets {
		if os.Key == key {
			return os, true
		}
	}
	return OptionSet{}, false
}
