/**
 * Native host contract for chat cards. The component type belongs to the
 * host binding. This entry can load without React, React Native or a DOM.
 */
import type { CardKindDefinition, CardResponse } from "./chat.js";
import { bool, filled, isObject, obj, oneOf } from "./check.js";
import { collector, type Issue } from "./issue.js";
import { CARD_PLACEMENTS, type CardPlacement } from "./placement.js";
import type { CardRef, CardRefEvent, CardRefResult } from "./ref.js";
import type { HostTheme } from "./theme.js";

export interface NativeCardPresentation {
  theme: "light" | "dark";
  placement?: CardPlacement;
  locale?: string;
  partial?: boolean;
}

export interface NativeCardContext extends NativeCardPresentation {
  hostTheme?: HostTheme;
  /** Offered only for a live, unanswered interactive card. */
  respond?: (action: CardResponse) => void;
}

export interface NativeCardRefHandle {
  /** Resolve a reference in a card using the same semantics as the chat mount. */
  ref(ref: CardRef | null, event: CardRefEvent): CardRefResult;
}

export interface NativeCardProps<Spec = unknown> {
  spec: Spec;
  context: NativeCardContext;
  /** Called with null when the renderer unmounts or withdraws its handle. */
  registerRef?: (handle: NativeCardRefHandle | null) => void;
}

/** The host supplies its component type without adding a framework dependency here. */
export interface NativeCardRenderer<Component> extends Pick<CardKindDefinition, "kind" | "validate" | "interactive"> {
  Component: Component;
}

/** Validate the data-only part of a context. Transport does not carry renderer callbacks. */
export function validateNativeCardPresentation(value: unknown): Issue[] {
  const { add, issues } = collector();
  if (!isObject(value)) {
    obj(add, "$", value);
    return issues;
  }
  oneOf(add, "$.theme", value.theme, ["light", "dark"]);
  if (value.placement !== undefined) oneOf(add, "$.placement", value.placement, CARD_PLACEMENTS);
  if (value.locale !== undefined) filled(add, "$.locale", value.locale, "must be a non-empty string");
  if (value.partial !== undefined) bool(add, "$.partial", value.partial);
  return issues;
}
