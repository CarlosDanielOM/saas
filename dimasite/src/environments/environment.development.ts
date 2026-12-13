export const environment = {
  production: false,
  DIMA_API: 'https://api.domdimabot.com',
  CLIENT_ID: 'jl9k3mi67pmrbl1bh67y07ezjdc4cf',
  TWITCH_API: 'https://api.twitch.tv/helix',
  DISCORD_URL: 'https://discord.gg/HdubYrkPXt',
  // Only for a developer's own local API (set it here, never commit it). The live API answers mock login
  // only from inside its own container: use scripts/owner-session.mjs to look at a preview logged in.
  MOCK_LOGIN_TOKEN: null as string | null
};
