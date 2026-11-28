import {useState, type CSSProperties} from 'react'
import {VStack} from '@astryxdesign/core/Layout'
import {Center} from '@astryxdesign/core/Center'
import {Text, Heading} from '@astryxdesign/core/Text'
import {TextInput} from '@astryxdesign/core/TextInput'
import {Button} from '@astryxdesign/core/Button'
import {Card} from '@astryxdesign/core/Card'
import {Icon} from '@astryxdesign/core/Icon'
import {Banner} from '@astryxdesign/core/Banner'
import {CubeIcon} from '@heroicons/react/24/outline'
import {login} from '../session'

const pageStyle: CSSProperties = {
  backgroundColor: 'var(--color-background-body)',
}

export default function LoginPage({onSignedIn}: {onSignedIn: (accessToken: string) => void}) {
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [isLoading, setIsLoading] = useState(false)
  const [error, setError] = useState('')

  const handleSignIn = async () => {
    setError('')
    if (!username || !password) {
      setError('请填写用户名和口令。')
      return
    }
    setIsLoading(true)
    try {
      const result = await login(username, password)
      if (result.status === 403 || !result.accessToken) {
        setError('凭证无效。')
        return
      }
      if (result.status !== 200) {
        setError('登录没有完成。')
        return
      }
      onSignedIn(result.accessToken)
    } catch {
      setError('登录没有完成。')
    } finally {
      setIsLoading(false)
    }
  }

  return (
    <Center role="main" axis="both" padding={6} minHeight="100vh" style={pageStyle}>
      <VStack gap={4} hAlign="center" style={{width: '100%'}}>
        <VStack gap={2} hAlign="center">
          <Icon icon={CubeIcon} size="lg" />
          <Text type="body" weight="bold" size="lg">
            baidudisk
          </Text>
        </VStack>

        <Card padding={8} width="100%" maxWidth={400}>
          <VStack gap={4} hAlign="stretch">
            <VStack gap={1} hAlign="center">
              <Heading level={2} accessibilityLevel={1}>
                登录
              </Heading>
              <Text type="body" color="secondary" size="sm">
                使用测试账号进入自己的文件
              </Text>
            </VStack>

            {error ? <Banner status="error" title={error} container="card" /> : null}

            <TextInput
              label="用户名"
              value={username}
              onChange={setUsername}
              type="text"
              size="lg"
              autoComplete="username"
              onEnter={handleSignIn}
            />

            <TextInput
              label="口令"
              value={password}
              onChange={setPassword}
              type="password"
              size="lg"
              autoComplete="current-password"
              onEnter={handleSignIn}
            />

            <Button
              label="登录"
              variant="primary"
              size="lg"
              isLoading={isLoading}
              onClick={handleSignIn}
            />
          </VStack>
        </Card>
      </VStack>
    </Center>
  )
}
