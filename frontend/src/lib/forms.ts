import { useCallback, useMemo, useState } from 'react';
import { useSearchParams } from 'react-router-dom';

export type QueryParams = Record<string, string | undefined>;

/** Current URL search params as a plain object (re-created only when the params change). */
export function useQuery(): QueryParams {
  const [params] = useSearchParams();
  return useMemo(() => Object.fromEntries(params.entries()), [params]);
}

/** Controlled form helper: values plus a per-field `bind()` for `value` / `onChange`. */
export function useForm<T extends Record<string, string>>(initial: T) {
  const [values, setValues] = useState<T>(initial);
  const set = useCallback((key: keyof T, value: string) => {
    setValues((prev) => ({ ...prev, [key]: value }));
  }, []);
  const reset = useCallback(() => setValues(initial), [initial]);
  const bind = useCallback(
    (key: keyof T) => ({
      value: values[key],
      onChange: (value: string) => set(key, value)
    }),
    [values, set]
  );
  return { values, set, bind, reset };
}

export function isEmail(value: string): boolean {
  return /^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(value.trim());
}
