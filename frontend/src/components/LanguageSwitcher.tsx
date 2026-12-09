import { motion } from 'motion/react';
import { LANGUAGES, setLocale, useLocale, useT } from '../i18n';
import { spring } from '../lib/ui';

/** Segmented 简体中文 / English pill with a sliding, critically damped thumb. */
export function LanguageSwitcher({ className = '' }: { className?: string }) {
  const locale = useLocale();
  const t = useT();
  return (
    <div className={`lang ${className}`.trim()} role="group" aria-label={t('nav.language')}>
      {LANGUAGES.map((language) => (
        <button
          key={language.code}
          type="button"
          role="radio"
          aria-checked={locale === language.code}
          className={`lang__option pressable${locale === language.code ? ' lang__option--active' : ''}`}
          onClick={() => setLocale(language.code)}
        >
          {locale === language.code ? <motion.span layoutId={`lang-thumb-${className}`} className="lang__thumb" transition={spring} /> : null}
          <span className="lang__label">{language.name}</span>
        </button>
      ))}
    </div>
  );
}
