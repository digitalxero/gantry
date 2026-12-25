export const identities = {
  yard: {
    name: 'Yard',
    letter: 'A',
    type: 'Manrope',
    text: 'Load a container onto a cluster ship. Work from a searchable fleet inventory.',
    site: 'Gantry crane',
    admin: 'Fleet inventory',
    colors: ['#FA571C', '#19222E', '#66717F', '#F5F6F8', '#FFFFFF'],
  },
  beacon: {
    name: 'Beacon',
    letter: 'B',
    type: 'Newsreader & Public Sans',
    text: 'Follow the harbor lights into a map of the fleet. Inspect a region in place.',
    site: 'Night harbor',
    admin: 'Regional map',
    colors: ['#071C26', '#81E4CD', '#E6F4F4', '#719AA6', '#FFBD62'],
  },
  relay: {
    name: 'Relay',
    letter: 'C',
    type: 'Bricolage Grotesque & DM Sans',
    text: 'Send a parcel through the delivery line. Manage clusters by environment.',
    site: 'Delivery line',
    admin: 'Environment board',
    colors: ['#E9E4FF', '#281B4D', '#663BE3', '#9BE7C9', '#FFBD47'],
  },
  draft: {
    name: 'Draft',
    letter: 'D',
    type: 'Barlow Condensed & IBM Plex',
    text: 'Inspect a controller blueprint. Start in a workbench with the chart diff open.',
    site: 'Technical drawing',
    admin: 'Change review',
    colors: ['#163FBC', '#FCFCF7', '#14284D', '#A2E9FF', '#506483'],
  },
} as const
export type Brand = keyof typeof identities
export const brands = Object.keys(identities) as Brand[]
