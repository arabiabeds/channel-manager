import { useEffect } from "react";

export const PRODUCT = "Channel Manager";

/** Sets the tab title: always the product name first, then the screen, so Channel Manager is never mistaken for
 *  Push Hub in a row of tabs. */
export function useDocumentTitle(parts: string[]): void {
  const title = [PRODUCT, ...parts.filter(Boolean)].join(" · ");
  useEffect(() => { document.title = title; }, [title]);
}
