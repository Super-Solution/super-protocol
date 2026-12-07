# Native chat cards

The `@supersolutions/super-protocol/chat-native` entry describes how a native
host renders a chat card. The existing card kind, wire spec, placement and
response stay shared with the browser host. The host binding supplies its own
component type through `NativeCardRenderer<Component>`.

Before rendering, the host validates the existing wire spec with the registered
validator. It passes the validated spec and the resolved context to the
component. The component can report an optional reference handle, and the host
can provide `respond` for a live interactive card. Interactive cards stay inline
and receive an action callback only when complete and unanswered.

The contract has no React, React Native or browser runtime dependency.
`validateNativeCardPresentation` checks the data-only context. The native
binding owns component lifecycles and callbacks. The conformance cases in
`conformance/chat-native.v1.json` pin the presentation validator.
