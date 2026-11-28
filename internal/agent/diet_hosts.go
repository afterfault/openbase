// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import "github.com/afterfault/openbase/internal/hostmatch"

// adHosts are advertising, analytics and tracking hosts the diet refuses
// (with their subdomains) when a page loads them as a third party, for
// everything but a top-level document. Ad networks are listed by domain:
// their domains only serve other sites. Analytics vendors whose domain is
// also their product (a dashboard, an API customers call) are listed by
// their tracker hostnames only. Hosts that also carry login or SSO code are
// never listed: connect.facebook.net serves both the Facebook pixel and
// Facebook Login's SDK, so it stays (TestDietNeverBlocksLogin).
var adHosts = []string{
	// Ad networks, exchanges and verification.
	"doubleclick.net", "googlesyndication.com", "googleadservices.com", "googletagservices.com",
	"adservice.google.com", "imasdk.googleapis.com", "fundingchoicesmessages.google.com", "amazon-adsystem.com",
	"adsrvr.org", "adnxs.com", "rubiconproject.com", "pubmatic.com", "openx.net", "casalemedia.com",
	"criteo.net", "static.criteo.com", "bidder.criteo.com", "taboola.com", "outbrain.com", "teads.tv",
	"sharethrough.com", "33across.com", "smartadserver.com", "yieldmo.com", "media.net", "bidswitch.net",
	"mathtag.com", "adform.net", "adsafeprotected.com", "doubleverify.com", "moatads.com", "adroll.com",
	"zemanta.com", "lijit.com", "sovrn.com", "indexww.com", "contextweb.com", "3lift.com", "triplelift.com",
	"gumgum.com", "id5-sync.com", "crwdcntrl.net", "tapad.com", "adlightning.com", "confiant-integrations.net",
	"bat.bing.com", "ads-twitter.com", "ads.linkedin.com", "snap.licdn.com", "analytics.tiktok.com",
	// Data brokers' sync and tag hosts.
	"krxd.net", "bluekai.com", "demdex.net", "omtrdc.net", "everesttech.net", "rlcdn.com", "agkn.com",
	"quantserve.com", "quantcount.com", "scorecardresearch.com",
	// Analytics tags and collectors (tracker hostnames, not the vendors' apps).
	"googletagmanager.com", "google-analytics.com", "clarity.ms", "nr-data.net", "js-agent.newrelic.com",
	"static.hotjar.com", "script.hotjar.com", "vars.hotjar.com", "hotjar.io", "cdn.mxpnl.com", "api-js.mixpanel.com",
	"cdn.segment.com", "api.segment.io", "cdn.amplitude.com", "api.amplitude.com", "api2.amplitude.com",
	"edge.fullstory.com", "rs.fullstory.com", "static.chartbeat.com", "ping.chartbeat.net",
	"cdn.parsely.com", "p1.parsely.com", "cdn.permutive.com", "api.permutive.com",
}

// passHosts are never intercepted: bot-check and captcha services that
// judge the client by its own TLS handshake, so a challenge they serve
// can only be passed with Chromium's handshake. Their tunnels are relayed
// untouched (and still counted). Sites that challenge the interceptor are
// learned at run time instead (egress.learned).
var passHosts = []string{
	"challenges.cloudflare.com", "captcha-delivery.com", "datadome.co", "perimeterx.net", "px-cdn.net",
	"px-cloud.net", "pxchk.net", "hcaptcha.com", "arkoselabs.com", "funcaptcha.com", "recaptcha.net",
}

// passHost reports whether host is, or is under, a passHosts entry.
func passHost(host string) bool { return passList.Match(host) }

// adHost reports whether host is, or is under, an adHosts entry.
func adHost(host string) bool { return adList.Match(host) }

// The lists are compiled once; an entry that is not a host, or that covers a
// public suffix, fails at start-up rather than matching too much.
var (
	passList = hostmatch.MustCompile(passHosts, hostmatch.Options{BareCoversSubdomains: true})
	adList   = hostmatch.MustCompile(adHosts, hostmatch.Options{BareCoversSubdomains: true})
)
