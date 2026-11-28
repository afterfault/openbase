// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import "strings"

// adHosts are advertising, analytics and tracking hosts the diet refuses
// (with their subdomains) for everything but a top-level document. The list
// is short on purpose: the big networks carry most of the bytes, and every
// entry is a host whose loss leaves the page's own content in place.
var adHosts = []string{
	"doubleclick.net", "googlesyndication.com", "googleadservices.com", "googletagservices.com",
	"googletagmanager.com", "google-analytics.com", "adservice.google.com", "pagead2.googlesyndication.com",
	"imasdk.googleapis.com", "fundingchoicesmessages.google.com", "amazon-adsystem.com", "adsrvr.org", "adnxs.com",
	"rubiconproject.com", "pubmatic.com", "openx.net", "casalemedia.com", "criteo.com", "criteo.net",
	"taboola.com", "outbrain.com", "teads.tv", "sharethrough.com", "33across.com", "smartadserver.com",
	"yieldmo.com", "media.net", "bidswitch.net", "mathtag.com", "adform.net", "adsafeprotected.com",
	"doubleverify.com", "moatads.com", "scorecardresearch.com", "quantserve.com", "quantcount.com",
	"chartbeat.com", "chartbeat.net", "hotjar.com", "hotjar.io", "clarity.ms", "mixpanel.com",
	"segment.io", "segment.com", "amplitude.com", "fullstory.com", "newrelic.com", "nr-data.net",
	"bat.bing.com", "ads-twitter.com", "analytics.twitter.com", "connect.facebook.net", "ads.linkedin.com",
	"snap.licdn.com", "analytics.tiktok.com", "krxd.net", "bluekai.com", "demdex.net", "omtrdc.net",
	"everesttech.net", "rlcdn.com", "agkn.com", "adroll.com", "zemanta.com", "lijit.com", "sovrn.com",
	"indexww.com", "contextweb.com", "3lift.com", "triplelift.com", "gumgum.com", "permutive.com",
	"permutive.app", "id5-sync.com", "liveramp.com", "crwdcntrl.net", "tapad.com", "adlightning.com",
	"confiant-integrations.net", "quantcast.com", "parsely.com", "parse.ly",
}

// adHost reports whether host is, or is under, an adHosts entry.
func adHost(host string) bool {
	for _, d := range adHosts {
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}
