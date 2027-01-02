import { useCallback, useEffect, useRef, useState } from 'react';
import { state } from '../js/app/shell.js';
import { Agents } from './agents/Agents';
import { Archive } from './archive/Archive';
import { Board } from './board/Board';
import { Health } from './health/Health';
import { Home } from './home/Home';
import { Login } from './login/Login';
import { Metrics } from './metrics/Metrics';
import { Projects } from './projects/Projects';
import { FactoryEmpty } from './shell/FactoryEmpty';
import { Header } from './shell/Header';
import { MobileDock } from './shell/MobileDock';
import { Sidebar } from './shell/Sidebar';
import { StaleBanner } from './shell/StaleBanner';
import { Task } from './task/Task';
import { useMediaQuery } from './ui/hooks';
import { DialogHost } from './ui/DialogHost';
import { Toasts } from './ui/Toasts';

const DESKTOP = '(min-width: 1024px)';
const SIDEBAR_KEY = 'factory_dashboard_sidebar_open';

function readSidebarOpen(): boolean {
  try {
    return localStorage.getItem(SIDEBAR_KEY) === '1';
  } catch {
    return false;
  }
}

function Screen() {
  switch (state.route.view) {
    case 'overview':
      return <Home />;
    case 'board':
      return <Board />;
    case 'archive':
      return <Archive />;
    case 'detail':
      return <Task />;
    case 'factory':
      return <FactoryEmpty />;
    case 'agents':
      return <Agents />;
    case 'projects':
      return <Projects />;
    case 'metrics':
      return <Metrics />;
    case 'health':
      return <Health />;
  }
}

// version changes on every commit, so that React draws the mutable state again.
export function App(_: { version: number }) {
  const desktop = useMediaQuery(DESKTOP);
  const [desktopOpen, setDesktopOpen] = useState(readSidebarOpen);
  const [drawerOpen, setDrawerOpen] = useState(false);
  const toggleRef = useRef<HTMLButtonElement>(null);

  useEffect(() => {
    if (desktop && drawerOpen) setDrawerOpen(false);
  }, [desktop, drawerOpen]);

  const toggle = useCallback(() => {
    if (desktop) {
      setDesktopOpen((prev) => {
        const next = !prev;
        try {
          localStorage.setItem(SIDEBAR_KEY, next ? '1' : '0');
        } catch {
          // ignore storage errors
        }
        return next;
      });
    } else {
      setDrawerOpen((prev) => !prev);
    }
  }, [desktop]);

  const closeDrawer = useCallback(() => setDrawerOpen(false), []);

  if (state.auth === 'unauthenticated') return <><Login /><DialogHost /><Toasts /></>;
  const open = desktop ? desktopOpen : drawerOpen;
  return (
    <>
      <DialogHost />
      <Toasts />
      <Header open={open} onToggle={toggle} toggleRef={toggleRef} />
      <Sidebar desktop={desktop} open={open} onClose={closeDrawer} onExpand={toggle} toggleRef={toggleRef} />
      {/* Behind the open drawer nothing takes the focus: only the header and the menu stay reachable. */}
      <div className={desktopOpen ? 'workspace is-sidebar-open' : 'workspace is-sidebar-closed'} inert={!desktop && open}>
        <StaleBanner />
        <Screen />
      </div>
      {/* On a task the console of the Lead takes the place of the dock. */}
      {!desktop && state.route.view !== 'detail' && <MobileDock inert={open} />}
    </>
  );
}
