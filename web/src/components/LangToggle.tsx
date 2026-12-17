import { useId } from "react";
import { LANGS, useLang, useT } from "../lib/i18n";

/** "Türkçe" and "English": the same segmented control as the mode switch; each name is written in its own language. */
export function LangToggle({ className = "" }: { className?: string }) {
  const { lang, setLang } = useLang();
  const t = useT();
  const labelId = useId();
  return (
    <div className={`mode ${className}`}>
      <span id={labelId} className="mode__label">{t("lang.label")}</span>
      <div className="seg" role="group" aria-labelledby={labelId}>
        {LANGS.map((l) => (
          <button key={l} type="button" className="seg__opt" lang={l} aria-pressed={lang === l} onClick={() => setLang(l)}>
            {t(l === "tr" ? "lang.tr" : "lang.en")}
          </button>
        ))}
      </div>
    </div>
  );
}
