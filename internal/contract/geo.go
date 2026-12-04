// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package contract

// countryDefaults are the locale and time zone of a country: its main
// language and its most populous zone.
var countryDefaults = map[string][2]string{
	"US": {"en-US", "America/New_York"}, "CA": {"en-CA", "America/Toronto"}, "MX": {"es-MX", "America/Mexico_City"},
	"BR": {"pt-BR", "America/Sao_Paulo"}, "AR": {"es-AR", "America/Argentina/Buenos_Aires"}, "GB": {"en-GB", "Europe/London"},
	"IE": {"en-IE", "Europe/Dublin"}, "FR": {"fr-FR", "Europe/Paris"}, "DE": {"de-DE", "Europe/Berlin"},
	"NL": {"nl-NL", "Europe/Amsterdam"}, "BE": {"nl-BE", "Europe/Brussels"}, "ES": {"es-ES", "Europe/Madrid"},
	"IT": {"it-IT", "Europe/Rome"}, "PT": {"pt-PT", "Europe/Lisbon"}, "CH": {"de-CH", "Europe/Zurich"},
	"AT": {"de-AT", "Europe/Vienna"}, "SE": {"sv-SE", "Europe/Stockholm"}, "NO": {"nb-NO", "Europe/Oslo"},
	"DK": {"da-DK", "Europe/Copenhagen"}, "FI": {"fi-FI", "Europe/Helsinki"}, "PL": {"pl-PL", "Europe/Warsaw"},
	"TR": {"tr-TR", "Europe/Istanbul"}, "IN": {"en-IN", "Asia/Kolkata"}, "JP": {"ja-JP", "Asia/Tokyo"},
	"KR": {"ko-KR", "Asia/Seoul"}, "SG": {"en-SG", "Asia/Singapore"}, "AU": {"en-AU", "Australia/Sydney"},
	"NZ": {"en-NZ", "Pacific/Auckland"}, "ZA": {"en-ZA", "Africa/Johannesburg"}, "AE": {"ar-AE", "Asia/Dubai"},
	"CN": {"zh-CN", "Asia/Shanghai"}, "HK": {"zh-HK", "Asia/Hong_Kong"}, "TW": {"zh-TW", "Asia/Taipei"},
	"ID": {"id-ID", "Asia/Jakarta"}, "TH": {"th-TH", "Asia/Bangkok"}, "VN": {"vi-VN", "Asia/Ho_Chi_Minh"},
	"PH": {"en-PH", "Asia/Manila"}, "MY": {"ms-MY", "Asia/Kuala_Lumpur"}, "PK": {"en-PK", "Asia/Karachi"},
	"BD": {"bn-BD", "Asia/Dhaka"}, "IL": {"he-IL", "Asia/Jerusalem"}, "SA": {"ar-SA", "Asia/Riyadh"},
	"EG": {"ar-EG", "Africa/Cairo"}, "NG": {"en-NG", "Africa/Lagos"}, "KE": {"en-KE", "Africa/Nairobi"},
	"CL": {"es-CL", "America/Santiago"}, "CO": {"es-CO", "America/Bogota"}, "PE": {"es-PE", "America/Lima"},
	"CZ": {"cs-CZ", "Europe/Prague"}, "GR": {"el-GR", "Europe/Athens"}, "HU": {"hu-HU", "Europe/Budapest"},
	"RO": {"ro-RO", "Europe/Bucharest"}, "UA": {"uk-UA", "Europe/Kyiv"}, "LU": {"fr-LU", "Europe/Luxembourg"},
}

// CountryDefaults is the locale and time zone a stealth session reports
// when it knows only the country it leaves from (an ISO 3166-1 alpha-2
// code in upper case); ok is false for a country not listed.
func CountryDefaults(country string) (locale, zone string, ok bool) {
	d, ok := countryDefaults[country]
	return d[0], d[1], ok
}
