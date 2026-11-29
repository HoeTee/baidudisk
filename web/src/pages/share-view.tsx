import {useEffect, useState} from 'react'
import {VStack} from '@astryxdesign/core/Layout'
import {Text, Heading} from '@astryxdesign/core/Text'
import {Button} from '@astryxdesign/core/Button'
import {Banner} from '@astryxdesign/core/Banner'
import {TextInput} from '@astryxdesign/core/TextInput'
import {SegmentedControl, SegmentedControlItem} from '@astryxdesign/core/SegmentedControl'
import {createShare, revokeShare, shareMessage} from '../session'

export default function ShareView({
  token,
  presetItemId,
  onLogout,
}: {
  token: string
  presetItemId: string
  onLogout: () => void
}) {
  const [itemKind, setItemKind] = useState('file')
  const [itemId, setItemId] = useState(presetItemId)
  const [recipient, setRecipient] = useState('')
  const [code, setCode] = useState('')
  const [expiresAt, setExpiresAt] = useState('')
  const [createdId, setCreatedId] = useState('')
  const [revokeId, setRevokeId] = useState('')
  const [notice, setNotice] = useState('')
  const [error, setError] = useState('')
  const [isCreating, setIsCreating] = useState(false)
  const [isRevoking, setIsRevoking] = useState(false)

  useEffect(() => {
    if (presetItemId) {
      setItemId(presetItemId)
      setItemKind('file')
    }
  }, [presetItemId])

  const create = async () => {
    setError('')
    setNotice('')
    if (!itemId || !recipient || !code) {
      setError('填写编号、接收人和提取码。')
      return
    }
    setIsCreating(true)
    try {
      const result = await createShare(token, {
        itemKind,
        itemId,
        recipientUsername: recipient,
        code,
        expiresAt,
      })
      if (result.status === 401) {
        onLogout()
        return
      }
      if (result.status !== 201 || !result.id) {
        setError(shareMessage(result.errorType, result.status))
        return
      }
      setCreatedId(result.id)
      setRevokeId(result.id)
      setNotice('分享已创建。把编号交给对方，对方登录后用提取码打开。')
    } catch {
      setError('请求没有完成。')
    } finally {
      setIsCreating(false)
    }
  }

  const revoke = async () => {
    setError('')
    setNotice('')
    if (!revokeId) {
      setError('填写要撤销的分享编号。')
      return
    }
    setIsRevoking(true)
    try {
      const result = await revokeShare(token, revokeId)
      if (result.status === 401) {
        onLogout()
        return
      }
      if (result.status !== 200) {
        setError(shareMessage(result.errorType, result.status))
        return
      }
      setNotice('分享已撤销。')
    } catch {
      setError('请求没有完成。')
    } finally {
      setIsRevoking(false)
    }
  }

  return (
    <VStack gap={4}>
      <Heading level={2}>分享给已登录用户</Heading>
      <Text type="body" color="secondary">
        接收人必须是已登录用户。提取码和到期时间由服务端判断。
      </Text>
      {error ? <Banner status="error" title={error} container="section" /> : null}
      {notice ? <Banner status="success" title={notice} container="section" /> : null}
      <SegmentedControl value={itemKind} onChange={setItemKind} label="分享对象">
        <SegmentedControlItem value="file" label="文件" />
        <SegmentedControlItem value="folder" label="文件夹" />
      </SegmentedControl>
      <TextInput label="编号" value={itemId} onChange={setItemId} />
      <TextInput label="接收人" value={recipient} onChange={setRecipient} autoComplete="off" />
      <TextInput label="提取码" value={code} onChange={setCode} type="password" autoComplete="off" />
      <TextInput
        label="到期时间"
        description="留空则不到期。使用 UTC，例如 2026-12-01T00:00:00Z。"
        value={expiresAt}
        onChange={setExpiresAt}
        isOptional
        autoComplete="off"
      />
      <Button label="创建分享" variant="primary" isLoading={isCreating} onClick={() => void create()} />
      {createdId ? (
        <Text type="body">分享编号 {createdId}</Text>
      ) : null}
      <Heading level={3}>撤销</Heading>
      <TextInput label="分享编号" value={revokeId} onChange={setRevokeId} autoComplete="off" />
      <Button label="撤销" variant="destructive" isLoading={isRevoking} onClick={() => void revoke()} />
    </VStack>
  )
}
