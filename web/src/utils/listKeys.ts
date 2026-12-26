import { useRef } from "react";

let nextListKey = 1;

/**
 * Assigns stable, monotonic React keys to editable list items that lack server IDs,
 * preserving input focus across in-place field edits without using raw array indices.
 */
export function useStableList<T>(items: readonly T[]): Array<{ item: T; index: number; key: string }> {
  const keysRef = useRef<string[]>([]);
  while (keysRef.current.length < items.length) {
    keysRef.current.push(`row-${nextListKey++}`);
  }
  if (keysRef.current.length > items.length) {
    keysRef.current.length = items.length;
  }
  return items.map((item, index) => ({ item, index, key: keysRef.current[index] }));
}

/**
 * Top-level hook for assigning stable React keys to nested editable lists
 * keyed by their parent row key.
 */
export function useNestedStableList() {
  const groupsRef = useRef<Map<string, string[]>>(new Map());
  return function withKeys<T>(groupKey: string, items: readonly T[]): Array<{ item: T; index: number; key: string }> {
    let keys = groupsRef.current.get(groupKey);
    if (!keys) {
      keys = [];
      groupsRef.current.set(groupKey, keys);
    }
    while (keys.length < items.length) {
      keys.push(`nested-${nextListKey++}`);
    }
    if (keys.length > items.length) {
      keys.length = items.length;
    }
    return items.map((item, index) => ({ item, index, key: keys[index] }));
  };
}
