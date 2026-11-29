import {useState} from 'react'
import {Theme} from '@astryxdesign/core/theme'
import {themes, defaultThemeSlug} from './astryx-themes'
import LoginPage from './pages/login-page'
import DetailPage from './pages/detail-page'
import QuotaPage from './pages/quota-page'
import GroupFoldersPage from './pages/group-folders-page'
import type {Section} from './pages/section-tabs'
import {endSession, TOKEN_KEY} from './session'

export default function App() {
  const [token, setToken] = useState<string | null>(() => sessionStorage.getItem(TOKEN_KEY))
  const [section, setSection] = useState<Section>('files')

  const signOut = async () => {
    const current = token
    if (current) {
      await endSession(current)
    }
    sessionStorage.removeItem(TOKEN_KEY)
    setToken(null)
    setSection('files')
  }

  const logout = () => {
    void signOut()
  }

  const page = () => {
    if (!token) {
      return null
    }
    if (section === 'quota') {
      return <QuotaPage token={token} onLogout={logout} onSection={setSection} />
    }
    if (section === 'groups') {
      return <GroupFoldersPage token={token} onLogout={logout} onSection={setSection} />
    }
    return <DetailPage token={token} onLogout={logout} section={section} onSection={setSection} />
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
