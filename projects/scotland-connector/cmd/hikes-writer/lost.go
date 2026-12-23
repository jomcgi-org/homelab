package main

import "slices"

const walkHighlands = "https://www.walkhighlands.co.uk/"

// lostRoutes are in the hub's catalogue of May 2025 but not in the factory's.
// Both kept one route for each start point, so a route could replace another one
// that starts at the same car park. A crawl did not bring them back, because the
// parser could not read a half kilometre and 55 of them have one (HOME-1239). A
// crawl cannot do it now, because WalkHighlands refused the writer on 2026-12-23.
//
// The first refresh with this list publishes them. Remove the list after that.
var lostRoutes = []walk{
	{URL: walkHighlands + "aberdeenshire/rattray-head.shtml", Name: "St Combs to Rattray Head", Lat: 57.6567, Lon: -1.90746, Distance: 9.5, Ascent: 46, Duration: 4},
	{URL: walkHighlands + "angus/mayar-driesh.shtml", Name: "Mayar and Driesh, Glen Clova", Lat: 56.8704, Lon: -3.17584, Distance: 14.5, Ascent: 835, Duration: 5.5},
	{URL: walkHighlands + "angus/mount-keen.shtml", Name: "Mount Keen from Glen Esk", Lat: 56.9115, Lon: -2.91052, Distance: 17.5, Ascent: 681, Duration: 6},
	{URL: walkHighlands + "argyll/beinn-mhic-mhonaidh.shtml", Name: "Beinn Mhic Mhonaidh, from Glen Orchy", Lat: 56.4479, Lon: -4.852, Distance: 13.5, Ascent: 752, Duration: 5},
	{URL: walkHighlands + "argyll/davaar-island.shtml", Name: "Davaar Island and the Crucifixion Cave", Lat: 55.4168, Lon: -5.5643, Distance: 6.5, Ascent: 35, Duration: 3},
	{URL: walkHighlands + "argyll/lauder-walk.shtml", Name: "Allt Robuic Waterfalls, Glenbranter", Lat: 56.1351, Lon: -5.0416, Distance: 3.5, Ascent: 125, Duration: 2},
	{URL: walkHighlands + "arran/caisteal-abhail.shtml", Name: "Caisteal Abhail, via North Glen Sannox", Lat: 55.673, Lon: -5.19294, Distance: 10.5, Ascent: 838, Duration: 6.5},
	{URL: walkHighlands + "arran/holy-island.shtml", Name: "Holy Isle - Mullach Mòr ascent", Lat: 55.5336, Lon: -5.08849, Distance: 7.5, Ascent: 425, Duration: 3.5},
	{URL: walkHighlands + "arran/laggan.shtml", Name: "Laggan circuit, from Lochranza", Lat: 55.7055, Lon: -5.28405, Distance: 11.5, Ascent: 330, Duration: 4},
	{URL: walkHighlands + "arran/sail-chalmadale.shtml", Name: "Sail Chalmadale, from Dougarie", Lat: 55.5802, Lon: -5.36211, Distance: 10.5, Ascent: 490, Duration: 5.5},
	{URL: walkHighlands + "borders/cademuir-forts.shtml", Name: "Cademuir Hill Forts and the Tweed, Peebles", Lat: 55.6496, Lon: -3.19039, Distance: 12.5, Ascent: 243, Duration: 4.5},
	{URL: walkHighlands + "borders/the-hirsel.shtml", Name: "Hirsel Country Park, Coldstream", Lat: 55.6505, Lon: -2.25534, Distance: 8.5, Ascent: 65, Duration: 2.5},
	{URL: walkHighlands + "cairngorms/anagach-woods.shtml", Name: "Anagach Woods and the River Spey, Grantown", Lat: 57.3313, Lon: -3.6079, Distance: 11.5, Ascent: 250, Duration: 3.5},
	{URL: walkHighlands + "cairngorms/aonach-beag.shtml", Name: "Aonach Beag: Four Munros from Culra", Lat: 56.8535, Lon: -4.4238, Distance: 18.5, Ascent: 1110, Duration: 9},
	{URL: walkHighlands + "cairngorms/ben-avon.shtml", Name: "Ben Avon via Gleann an-Slugain", Lat: 57.0057, Lon: -3.3381, Distance: 33.5, Ascent: 1004, Duration: 10},
	{URL: walkHighlands + "cairngorms/leathad-an-taobhain.shtml", Name: "Leathad an Taobhain and Càrn Dearg Mòr", Lat: 57.0631, Lon: -3.897, Distance: 33.5, Ascent: 989, Duration: 10},
	{URL: walkHighlands + "cairngorms/meallabhuachaille.shtml", Name: "Meall a' Bhuachaille circuit, Glenmore", Lat: 57.1675, Lon: -3.6936, Distance: 8.5, Ascent: 543, Duration: 4.5},
	{URL: walkHighlands + "cairngorms/sgor-buidhe.shtml", Name: "Sgòr Buidhe circuit, Ballater", Lat: 57.0501, Lon: -3.0406, Distance: 11.5, Ascent: 410, Duration: 3.5},
	{URL: walkHighlands + "cairngorms/the-fara.shtml", Name: "The Fara, Dalwhinnie", Lat: 56.9327, Lon: -4.2469, Distance: 21.5, Ascent: 775, Duration: 7.5},
	{URL: walkHighlands + "fife-stirling/ben-cleuch.shtml", Name: "Ben Cleuch circular", Lat: 56.1571, Lon: -3.7492, Distance: 9.5, Ascent: 731, Duration: 6},
	{URL: walkHighlands + "fortwilliam/alltnacalliche.shtml", Name: "Allt na Calliche Trail, near Invergarry", Lat: 57.0713, Lon: -4.83329, Distance: 4.5, Ascent: 145, Duration: 2},
	{URL: walkHighlands + "fortwilliam/aonachs-gondola.shtml", Name: "Aonach Mòr and Beag via the Gondola", Lat: 56.8364, Lon: -4.9729, Distance: 9.5, Ascent: 860, Duration: 5.5},
	{URL: walkHighlands + "fortwilliam/beinn-na-caillich-knoydart.shtml", Name: "Beinn na Caillich, from Inverie", Lat: 57.0383, Lon: -5.6852, Distance: 21.5, Ascent: 1048, Duration: 9},
	{URL: walkHighlands + "fortwilliam/carnmordeargarete.shtml", Name: "Ben Nevis by the Càrn Mòr Dearg Arête", Lat: 56.8419, Lon: -5.0432, Distance: 17.5, Ascent: 1506, Duration: 11},
	{URL: walkHighlands + "fortwilliam/sgurrthuilm.shtml", Name: "Sgùrr Thuilm and Sgùrr nan Coireachan", Lat: 56.8711, Lon: -5.4364, Distance: 23.5, Ascent: 1428, Duration: 12},
	{URL: walkHighlands + "fortwilliam/silver-walk.shtml", Name: "Silver Walk to Castle Tioram, near Kinlochmoidart", Lat: 56.778, Lon: -5.7407, Distance: 12.5, Ascent: 513, Duration: 4.5},
	{URL: walkHighlands + "fortwilliam/stob-dubh.shtml", Name: "Stob Dubh, Glen Etive", Lat: 56.6181, Lon: -4.9396, Distance: 11.5, Ascent: 1005, Duration: 8},
	{URL: walkHighlands + "galloway/burns-dumfries.shtml", Name: "Burns walk circular, Dumfries", Lat: 55.0669, Lon: -3.6125, Distance: 7.5, Ascent: 48, Duration: 2.5},
	{URL: walkHighlands + "galloway/clints-of-dromore-outbye.shtml", Name: "Mountain End trail, Clints of Dromore, Fleet Valley", Lat: 54.9477, Lon: -4.2583, Distance: 6.5, Ascent: 246, Duration: 3.5},
	{URL: walkHighlands + "galloway/mid-hill.shtml", Name: "Calfield Rig and Mid Hill, Langholm", Lat: 55.154, Lon: -3.0004, Distance: 11.5, Ascent: 298, Duration: 4},
	{URL: walkHighlands + "glasgow/fintry-bay-cumbrae.shtml", Name: "Fintry Bay, Great Cumbrae", Lat: 55.7511, Lon: -4.9327, Distance: 7.5, Ascent: 45, Duration: 2.5},
	{URL: walkHighlands + "islands/canna-coast.shtml", Name: "Canna Coastal circuit", Lat: 57.0564, Lon: -6.4912, Distance: 19.5, Ascent: 581, Duration: 9},
	{URL: walkHighlands + "islay-jura/paps-of-jura.shtml", Name: "The Paps of Jura", Lat: 55.8789, Lon: -5.9268, Distance: 16.5, Ascent: 1401, Duration: 10},
	{URL: walkHighlands + "kintail/Achralaig.shtml", Name: "A' Chralaig and Mullach Fraoch-choire", Lat: 57.1596, Lon: -5.1647, Distance: 13, Ascent: 1150, Duration: 8},
	{URL: walkHighlands + "kintail/lochachaidhnahinich.shtml", Name: "Loch Achaidh na h-Inich from Balmacara", Lat: 57.2927, Lon: -5.64139, Distance: 11.5, Ascent: 380, Duration: 4},
	{URL: walkHighlands + "lochlomond/ben-vorlich-lomond.shtml", Name: "Ben Vorlich via Loch Sloy", Lat: 56.2516, Lon: -4.70884, Distance: 13.5, Ascent: 945, Duration: 6.5},
	{URL: walkHighlands + "lochlomond/callander-leny.shtml", Name: "Callander to Falls of Leny circuit", Lat: 56.2442, Lon: -4.2187, Distance: 7.5, Ascent: 55, Duration: 3},
	{URL: walkHighlands + "lochlomond/doon-hill.shtml", Name: "Doon Hill and Fairy Knowe, Aberfoyle", Lat: 56.1781, Lon: -4.3832, Distance: 6.5, Ascent: 124, Duration: 2},
	{URL: walkHighlands + "lochlomond/meall-glas.shtml", Name: "Meall Glas and Sgiath Chuil from Glen Dochart", Lat: 56.4148, Lon: -4.5172, Distance: 15.5, Ascent: 1182, Duration: 9},
	{URL: walkHighlands + "lochlomond/rowardennan.shtml", Name: "Sallochy to Rowardennan", Lat: 56.1275, Lon: -4.6085, Distance: 4.5, Ascent: 130, Duration: 1.5},
	{URL: walkHighlands + "lothian/almondell.shtml", Name: "Almondell and Lin's Mill Aqueduct, near Livingston", Lat: 55.8946, Lon: -3.4777, Distance: 10.5, Ascent: 102, Duration: 3.5},
	{URL: walkHighlands + "lothian/new-town.shtml", Name: "New Town, Edinburgh", Lat: 55.953, Lon: -3.1901, Distance: 3.5, Ascent: 15, Duration: 1.5},
	{URL: walkHighlands + "mull/livingstone-walk.shtml", Name: "Livingstone walk, Ulva", Lat: 56.4808, Lon: -6.1532, Distance: 7.5, Ascent: 185, Duration: 4},
	{URL: walkHighlands + "outer-hebrides/roineabhal.shtml", Name: "Roineabhal, from Rodel", Lat: 57.7411, Lon: -6.9623, Distance: 7.5, Ascent: 453, Duration: 4},
	{URL: walkHighlands + "perthshire/beinn-mholach.shtml", Name: "Beinn Mholach, from Dalnaspidal", Lat: 56.8308, Lon: -4.22154, Distance: 23.5, Ascent: 476, Duration: 7.5},
	{URL: walkHighlands + "perthshire/craig-varr.shtml", Name: "Craig Varr, Kinloch Rannoch", Lat: 56.7009, Lon: -4.1876, Distance: 4.5, Ascent: 340, Duration: 2.5},
	{URL: walkHighlands + "perthshire/loch-ordie.shtml", Name: "Loch Ordie and Deuchary Hill, Dunkeld", Lat: 56.5752, Lon: -3.59148, Distance: 23.5, Ascent: 640, Duration: 7},
	{URL: walkHighlands + "skye/duncaan.shtml", Name: "Dùn Caan", Lat: 57.3505, Lon: -6.0818, Distance: 15.5, Ascent: 540, Duration: 6},
	{URL: walkHighlands + "skye/hartaval.shtml", Name: "Hartaval and Baca Ruadh", Lat: 57.4977, Lon: -6.1594, Distance: 19, Ascent: 1230, Duration: 8},
	{URL: walkHighlands + "skye/ramasaigorbost.shtml", Name: "Ramasaig to Orbost", Lat: 57.4002, Lon: -6.7237, Distance: 22.5, Ascent: 974, Duration: 10},
	{URL: walkHighlands + "skye/sgurrnastri.shtml", Name: "Sgùrr na Strì", Lat: 57.2905, Lon: -6.1714, Distance: 23.5, Ascent: 645, Duration: 8},
	{URL: walkHighlands + "sutherland/wick-castle.shtml", Name: "Wick Old Castle circuit", Lat: 58.4429, Lon: -3.0948, Distance: 7.5, Ascent: 80, Duration: 2},
	{URL: walkHighlands + "torridon/airigh-drishaig.shtml", Name: "Airigh-drishaig and Uags circuit, Toscaig", Lat: 57.3727, Lon: -5.81064, Distance: 19.5, Ascent: 680, Duration: 8},
	{URL: walkHighlands + "torridon/Beinnalligin.shtml", Name: "Beinn Alligin", Lat: 57.5589, Lon: -5.56391, Distance: 10.5, Ascent: 1190, Duration: 8},
	{URL: walkHighlands + "torridon/lochan-fada.shtml", Name: "Lochan Fada and Gleann Bianasdail circuit, Kinlochewe", Lat: 57.6086, Lon: -5.2867, Distance: 22.5, Ascent: 590, Duration: 8},
	{URL: walkHighlands + "ullapool/ben-more-coigach.shtml", Name: "Ben Mór Coigach and Sgùrr an Fhìdhleir", Lat: 57.9844, Lon: -5.2805, Distance: 10.5, Ascent: 870, Duration: 7},
	{URL: walkHighlands + "ullapool/creag-rainich.shtml", Name: "Creag Rainich, via Loch a'Bhraoin", Lat: 57.7374, Lon: -5.09, Distance: 17.5, Ascent: 620, Duration: 7},
}

// restoreLost adds lostRoutes to a snapshot that has none of them. A snapshot
// with one of them had the whole list before, and a later catalogue can drop a
// route that WalkHighlands removed.
func restoreLost(data *snapshot) {
	lost := map[string]bool{}
	routes := slices.Clone(lostRoutes)
	for i, w := range routes {
		routes[i].ID, lost[w.URL] = startID(w), true
	}
	if !slices.ContainsFunc(data.Walks, func(w walk) bool { return lost[w.URL] }) {
		merge(data, crawl{routes: routes})
	}
}
