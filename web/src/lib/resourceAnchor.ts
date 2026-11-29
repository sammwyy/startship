import { useEffect, useRef } from "react";
import { useLocation } from "react-router-dom";

export function useResourceAnchor(prefix: string, resources?: unknown) {
  const { hash, key } = useLocation();
  const focused = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (focused.current === key || !hash.startsWith(`#${prefix}-`)) return;
    const target = document.getElementById(hash.slice(1));
    if (!target) return;
    focused.current = key;
    target.focus({ preventScroll: true });
    target.scrollIntoView?.({ block: "nearest" });
  }, [hash, key, prefix, resources]);
}
