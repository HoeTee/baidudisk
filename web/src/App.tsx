import {useState} from 'react'
import {Theme} from '@astryxdesign/core/theme'
import {themes, defaultThemeSlug} from './astryx-themes'
import LoginPage from './pages/login-page'
import DetailPage from './pages/detail-page'
import QuotaPage from './pages/quota-page'
import GroupFoldersPage from './pages/group-folders-page'
import TrashPage from './pages/trash-page'
import VersionsPage from './pages/versions-page'
import OperationsPage from './pages/operations-page'
import type {Section} from './pages/section-tabs'
import {endSession, TOKEN_KEY, type DiskFile} from './session'

type Screen =
  | {name: 'section'; section: Section}
  | {name: 'trash'}
  | {name: 'logs'}
  | {name: 'versions'; file: DiskFile}

export default function App() {
  const [token, setToken] = useState<string | null>(() => sessionStorage.getItem(TOKEN_KEY))
  const [screen, setScreen] = useState<Screen>({name: 'section', section: 'files'})

  const signOut = async () => {
    const current = token
    if (current) {
      await endSession(current)
    }
    sessionStorage.removeItem(TOKEN_KEY)
    setToken(null)
    setScreen({name: 'section', section: 'files'})
  }

  const logout = () => {
    void signOut()
  }

  const openSection = (section: Section) => setScreen({name: 'section', section})

  const page = () => {
    if (!token) {
      return null
    }
    if (screen.name === 'trash') {
      return (
        <TrashPage
          token={token}
          onLogout={logout}
          onBack={() => setScreen({name: 'section', section: 'files'})}
        />
      )
    }
    if (screen.name === 'logs') {
      return (
        <OperationsPage
          token={token}
          onLogout={logout}
          onBack={() => setScreen({name: 'section', section: 'files'})}
        />
      )
    }
    if (screen.name === 'versions') {
      return (
        <VersionsPage
          token={token}
          file={screen.file}
          onLogout={logout}
          onBack={() => setScreen({name: 'section', section: 'files'})}
        />
      )
    }
    if (screen.section === 'quota') {
      return <QuotaPage token={token} onLogout={logout} onSection={openSection} />
    }
    if (screen.section === 'groups') {
      return <GroupFoldersPage token={token} onLogout={logout} onSection={openSection} />
    }
    return (
      <DetailPage
        token={token}
        onLogout={logout}
        section={screen.section}
        onSection={openSection}
        onOpenTrash={() => setScreen({name: 'trash'})}
        onOpenLogs={() => setScreen({name: 'logs'})}
        onOpenVersions={(file) => setScreen({name: 'versions', file})}
      />
    )
  }

  return (
    <Theme theme={themes[defaultThemeSlug]}>
      {token ? (
        page()
      ) : (
        <LoginPage
          onSignedIn={(accessToken) => {
            sessionStorage.setItem(TOKEN_KEY, accessToken)
            setToken(accessToken)
          }}
        />
      )}
    </Theme>
  )
}
