// Slice 1 placeholder for the Desktop GUI part. The inbox panel, notifications,
// badge, and RPC wiring are added by slice 8. OpenCode Desktop loads this only
// on app builds that support the contract-1.23 plugin.toml manifest.
const plugin = require("@opencode/plugin")

module.exports = plugin.defineWindow((_ctx) => {})
