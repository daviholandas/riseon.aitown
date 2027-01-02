import { useEffect, useRef } from 'react';
import { renderSafeMarkdown, sanitizeText } from '../../js/app/shell.js';

export function Markdown({ text, className = '', hidden = false }: { text: string; className?: string; hidden?: boolean }) {
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    ref.current?.replaceChildren(renderSafeMarkdown(sanitizeText(text)));
  }, [text]);
  return <div ref={ref} className={`markdown-body ${className}`.trim()} hidden={hidden} />;
}
