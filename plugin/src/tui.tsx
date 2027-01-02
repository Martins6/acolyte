import { Plugin } from "@opencode/plugin/tui"

// Slice 1 placeholder: the delivery inbox, presence awareness, badges, and
// notification handling are added by slice 4. The TUI part exists so the
// package exports and load path are exercised early.
export default Plugin.define({
  id: "acolyte.tui",
  setup() {
    return () => {}
  },
})
