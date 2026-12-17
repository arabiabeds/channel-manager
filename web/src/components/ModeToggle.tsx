import { useId } from "react";
import { useT } from "../lib/i18n";
import { useMode } from "../lib/theme";

/** "Gündüz" and "Gece" (Light and Dark): two real buttons, the one on screen carries aria-pressed. */
export function ModeToggle({ className = "" }: { className?: string }) {
  const { mode, setMode } = useMode();
  const t = useT();
  const labelId = useId();
  return (
    <div className={`mode ${className}`}>
      <span id={labelId} className="mode__label">{t("mode.label")}</span>
      <div className="seg" role="group" aria-labelledby={labelId}>
        <button type="button" className="seg__opt" aria-pressed={mode === "light"} onClick={() => setMode("light")}>{t("mode.light")}</button>
        <button type="button" className="seg__opt" aria-pressed={mode === "dark"} onClick={() => setMode("dark")}>{t("mode.dark")}</button>
      </div>
    </div>
  );
}
