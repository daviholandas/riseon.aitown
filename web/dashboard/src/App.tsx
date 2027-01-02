import { state } from '../js/app/shell.js';
import { LegacyView } from './bridge/LegacyView';
import { Login } from './login/Login';
import { Header } from './shell/Header';
import { MobileDock } from './shell/MobileDock';
import { StaleBanner } from './shell/StaleBanner';
import { useMediaQuery } from './ui/hooks';

const DESKTOP = '(min-width: 1024px)';

// version changes on every commit, so that React draws the mutable state again.
export function App(_: { version: number }) {
  const desktop = useMediaQuery(DESKTOP);
  if (state.auth === 'unauthenticated') return <Login />;
  return (
    <>
      <Header desktop={desktop} />
      <StaleBanner />
      <LegacyView />
      {!desktop && <MobileDock />}
    </>
  );
}
