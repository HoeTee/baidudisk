import { useEffect } from 'react';
import { BrowserRouter, Navigate, Outlet, Route, Routes, useLocation, useSearchParams } from 'react-router-dom';
import { DualRailShell } from './shell/DualRailShell';
import { LoginPage } from './pages/LoginPage';
import { FilesPage } from './pages/FilesPage';
import { PublicSharePage } from './pages/PublicSharePage';
import { BootPage, PlaceholderPage } from './pages/PlaceholderPage';
import { UnreachablePage } from './pages/UnreachablePage';
import { TrashPage } from './pages/TrashPage';
import { LibraryPage } from './pages/LibraryPage';
import { ProfilePage } from './pages/ProfilePage';
import { SharingPage } from './pages/SharingPage';
import { GroupsPage } from './pages/GroupsPage';
import { AdminPage } from './pages/AdminPage';
import { useT } from './i18n';
import { bootstrap, useSession } from './state/session';
import { safeNextPath } from './lib/redirect';

/** Wait for GET /api/config + the session probe before rendering anything that depends on them. */
function useBootstrap() {
  const session = useSession();
  useEffect(() => {
    void bootstrap();
  }, []);
  return session;
}

/** Keep the attempted location so a successful sign-in can return the user there. */
function RequireAuth() {
  const session = useBootstrap();
  const location = useLocation();
  if (session.status === 'booting') return <BootPage />;
  if (session.status === 'unreachable') return <UnreachablePage message={session.error} />;
  if (session.status !== 'authenticated') {
    const from = location.pathname + location.search;
    return <Navigate to="/login" replace state={{ from }} />;
  }
  return <Outlet />;
}

/** `/login` is public; an already-signed-in user is sent on to where `next` names, or the files workspace. */
function LoginRoute() {
  const session = useBootstrap();
  const [params] = useSearchParams();
  if (session.status === 'booting') return <BootPage />;
  if (session.status === 'unreachable') return <UnreachablePage message={session.error} />;
  if (session.status === 'authenticated') return <Navigate to={safeNextPath(params.get('next')) ?? '/files'} replace />;
  return <LoginPage />;
}

function UpgradePage() {
  const t = useT();
  return <PlaceholderPage title={t('nav.upgrade')} hint={t('common.comingSoon')} />;
}

function ProtectedSections() {
  return (
    <Routes>
      <Route element={<DualRailShell />}>
        <Route path="/files" element={<FilesPage />} />
        <Route path="/files/:folderId" element={<FilesPage />} />
        <Route path="/shared" element={<SharingPage mode="mine" />} />
        <Route path="/shared-with-me" element={<SharingPage mode="incoming" />} />
        <Route path="/favorites" element={<LibraryPage kind="favorites" />} />
        <Route path="/recent" element={<LibraryPage kind="recent" />} />
        <Route path="/changes" element={<LibraryPage kind="changes" />} />
        <Route path="/search" element={<LibraryPage kind="search" />} />
        <Route path="/photos" element={<LibraryPage kind="photos" />} />
        <Route path="/music" element={<LibraryPage kind="music" />} />
        <Route path="/trash" element={<TrashPage />} />
        <Route path="/groups" element={<GroupsPage />} />
        <Route path="/admin" element={<AdminPage section="overview" />} />
        <Route path="/admin/users" element={<AdminPage section="users" />} />
        <Route path="/admin/drives" element={<AdminPage section="drives" />} />
        <Route path="/admin/operations" element={<AdminPage section="operations" />} />
        <Route path="/profile" element={<ProfilePage />} />
        <Route path="/account" element={<ProfilePage />} />
        <Route path="/upgrade" element={<UpgradePage />} />
        <Route path="*" element={<Navigate to="/files" replace />} />
      </Route>
    </Routes>
  );
}

export default function App() {
  return (
    <BrowserRouter>
      <Routes>
        <Route path="/login" element={<LoginRoute />} />
        <Route path="/s/:token" element={<PublicSharePage />} />
        <Route element={<RequireAuth />}>
          <Route path="/*" element={<ProtectedSections />} />
        </Route>
      </Routes>
    </BrowserRouter>
  );
}
