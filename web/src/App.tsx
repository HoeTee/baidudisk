import {useState} from 'react'
import {Theme} from '@astryxdesign/core/theme'
import {themes, defaultThemeSlug} from './astryx-themes'
import LoginPage from './pages/login-page'
import DetailPage from './pages/detail-page'
import {endSession, TOKEN_KEY} from './session'

export default function App() {
  const [token, setToken] = useState<string | null>(() => sessionStorage.getItem(TOKEN_KEY))

  const signOut = async () => {
    const current = token
    if (current) {
      await endSession(current)
    }
    sessionStorage.removeItem(TOKEN_KEY)
    setToken(null)
  }

  return (
    <Theme theme={themes[defaultThemeSlug]}>
      {token ? (
        <DetailPage token={token} onLogout={() => void signOut()} />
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
