package rules

import "strings"

var templateLanguageIndex = map[string]int{"de": 0, "en": 1, "fr": 2, "it": 3, "es": 4}

func templateLanguage(locale string) string {
	if i := strings.IndexAny(locale, "-_"); i >= 0 {
		locale = locale[:i]
	}
	locale = strings.ToLower(locale)
	if _, ok := templateLanguageIndex[locale]; ok {
		return locale
	}
	return "de"
}

var templateWeekdays = map[string][7]string{
	"de": {"Sonntag", "Montag", "Dienstag", "Mittwoch", "Donnerstag", "Freitag", "Samstag"},
	"en": {"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"},
	"fr": {"dimanche", "lundi", "mardi", "mercredi", "jeudi", "vendredi", "samedi"},
	"it": {"domenica", "lunedì", "martedì", "mercoledì", "giovedì", "venerdì", "sabato"},
	"es": {"domingo", "lunes", "martes", "miércoles", "jueves", "viernes", "sábado"},
}

// Keep the five columns in templateLanguageIndex order. Parity is checked
// against the weather labels used by the rule editor.
var templateWeather = map[string][5]string{
	"klar":                        {"Klar", "Clear", "Dégagé", "Sereno", "Despejado"},
	"überwiegend klar":            {"Überwiegend klar", "Mostly clear", "Plutôt dégagé", "Prevalentemente sereno", "Mayormente despejado"},
	"teilweise bewölkt":           {"Teilweise bewölkt", "Partly cloudy", "Partiellement nuageux", "Parzialmente nuvoloso", "Parcialmente nublado"},
	"bedeckt":                     {"Bedeckt", "Overcast", "Couvert", "Coperto", "Cubierto"},
	"unbekannt":                   {"Unbekannt", "Unknown", "Inconnu", "Sconosciuto", "Desconocido"},
	"Nebel":                       {"Nebel", "Fog", "Brouillard", "Nebbia", "Niebla"},
	"Nieselregen":                 {"Nieselregen", "Drizzle", "Bruine", "Pioviggine", "Llovizna"},
	"gefrierender Nieselregen":    {"Gefrierender Nieselregen", "Freezing drizzle", "Bruine verglaçante", "Pioviggine gelata", "Llovizna helada"},
	"Regen":                       {"Regen", "Rain", "Pluie", "Pioggia", "Lluvia"},
	"gefrierender Regen":          {"Gefrierender Regen", "Freezing rain", "Pluie verglaçante", "Pioggia gelata", "Lluvia helada"},
	"Schneefall":                  {"Schneefall", "Snowfall", "Chute de neige", "Nevicata", "Nevada"},
	"Schneegriesel":               {"Schneegriesel", "Snow grains", "Neige en grains", "Neve granulosa", "Cinarra"},
	"Regenschauer":                {"Regenschauer", "Rain showers", "Averses de pluie", "Rovesci di pioggia", "Chubascos de lluvia"},
	"Schneeschauer":               {"Schneeschauer", "Snow showers", "Averses de neige", "Rovesci di neve", "Chubascos de nieve"},
	"Gewitter":                    {"Gewitter", "Thunderstorm", "Orage", "Temporale", "Tormenta"},
	"Gewitter mit leichtem Hagel": {"Gewitter mit leichtem Hagel", "Thunderstorm with light hail", "Orage avec faible grêle", "Temporale con grandine leggera", "Tormenta con granizo leve"},
	"Gewitter mit starkem Hagel":  {"Gewitter mit starkem Hagel", "Thunderstorm with heavy hail", "Orage avec forte grêle", "Temporale con grandine intensa", "Tormenta con granizo fuerte"},
}
