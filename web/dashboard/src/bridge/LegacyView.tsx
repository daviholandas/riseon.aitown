import { useLayoutEffect, useRef } from 'react';
import { renderLegacyView } from '../../js/app/shell.js';

// LegacyView mounts the DOM node that a view module returns. It draws again on every commit of the app, and React
// never owns what is inside <main>. Delete this folder when the last screen is a component.
export function LegacyView() {
  const main = useRef<HTMLElement>(null);
  useLayoutEffect(() => {
    main.current?.replaceChildren(renderLegacyView());
  });
  return <main id="main-content" tabIndex={-1} ref={main} />;
}
