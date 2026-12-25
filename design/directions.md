# Gantry design study

A platform engineer has to decide whether a controller change is safe for one cluster. Each direction puts a different piece of evidence first. A single fictional fleet makes the consequences comparable. The interface uses the terms cluster, controller, deployment and environment throughout. The crane is a visual idea, never a vocabulary test.

## A / Yard

Signal orange #FA571C, graphite #19222E, zinc #66717F, concrete #F5F6F8, white #FFFFFF. Use Manrope for a strong, closely spaced headline and clear table text. Left-align copy and numeric columns with their headers. Use an orange crane holding a container above a ship as the mark. The three vessels in the hero are selectable deployment targets. The console starts with a fleet inventory, with a second view that puts the operator back at the crane.

```
[crane   Gantry]              [navigation]    [console]
[headline       ]    [       crane and rigging        ]
[summary        ]    [          suspended load        ]
[actions        ]    [   three selectable ships       ]

[nav] [ fleet totals and upgrade status               ]
[   ] [ filter     cluster table       row actions    ]
```

## B / Beacon

Deep water #071C26, sea glass #81E4CD, fog #E6F4F4, steel #719AA6, amber #FFBD62. Use Newsreader for display and Public Sans for operational detail. Center the site along the waterline. In the console, place the selected cluster's information next to its position on a map.

```
[beacon Gantry]          [navigation]         [console]
[               headline on open sky                 ]
[                actions and scope                   ]
[harbor lights             water             cranes   ]

[logo       horizontal console navigation       user ]
[            region map           ] [cluster details  ]
[            event history                            ]
```

## C / Relay

Lilac #E9E4FF, plum #281B4D, violet #663BE3, mint #9BE7C9, mango #FFBD47. Use Bricolage Grotesque for the wordmark and display with DM Sans for controls. Center a short invitation over an illustrated conveyor. Make the motion answer a test push and echo the parcels in the console's environment lanes.

```
[rounded mark]          [navigation]         [console]
[             headline and send action               ]
[Git parcel] === [check] === [delivery] === [clusters]

[tools] [development] [staging] [production]
[     ] [cluster    ] [cluster] [cluster   ]
```

## D / Draft

Blueprint #163FBC, chalk #FCFCF7, ink #14284D, cyan #A2E9FF, pencil #506483. Use Barlow Condensed for bold narrow display, IBM Plex Sans for the workbench and IBM Plex Mono for manifests. Use the engineering drawing to show where the controller changes an example workload. Keep file navigation and change review visible together.

```
[stack mark and wordmark]            [nav] [console]
[declarative title]  [blueprint of rendered layers ]
[short explanation]  [toggle current or candidate  ]

[compact tools / target / version / account        ]
[chart tree      ] [manifest diff        ] [action ]
```

## Design review

An initial dashboard of summary tiles put the same task in the same place four times. The revised designs start with inventory, geography, release stages and a concrete file change. Decorative activity charts gave way to live demo events. The crane also leads straight into an upgrade preview for the selected ship. Each site must still explain the same operational promise, and every console must let the operator check the same result. A small comparison control stays outside the brand, with a way to hide it.
