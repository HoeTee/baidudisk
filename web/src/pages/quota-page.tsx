import {useCallback, useEffect, useState} from 'react'
import {VStack} from '@astryxdesign/core/Layout'
import {Text} from '@astryxdesign/core/Text'
import {Button} from '@astryxdesign/core/Button'
import {Banner} from '@astryxdesign/core/Banner'
import {Selector} from '@astryxdesign/core/Selector'
import {TextInput} from '@astryxdesign/core/TextInput'
import AccountFrame from './account-frame'
import type {Section} from './section-tabs'
import {
  GIBIBYTE,
  assignQuota,
  currentAccount,
  listDirectory,
  type Account,
  type DirectoryUser,
} from '../session'

const UNIT = '1 G = 1 GiB = 1,073,741,824 字节'

function formatBytes(bytes: number) {
  const gib = bytes / GIBIBYTE
  return `${bytes.toLocaleString('zh-CN')} 字节（${gib.toLocaleString('zh-CN', {maximumFractionDigits: 2})} GiB）`
}

export default function QuotaPage({
  token,
  onLogout,
  onSection,
}: {
  token: string
  onLogout: () => void
  onSection: (value: Section) => void
}) {
  const [account, setAccount] = useState<Account | null>(null)
  const [directory, setDirectory] = useState<DirectoryUser[]>([])
  const [selectedId, setSelectedId] = useState<string | undefined>(undefined)
  const [gib, setGib] = useState('1')
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [isSaving, setIsSaving] = useState(false)

  const load = useCallback(async () => {
    const me = await currentAccount(token)
    if (me.status === 401) {
      onLogout()
      return
    }
    if (!me.body) {
      setError('没有读到当前账号。')
      return
    }
    setAccount(me.body)
    if (me.body.role !== 'admin' && me.body.role !== 'owner') {
      return
    }
    const listed = await listDirectory(token)
    if (listed.status === 401) {
      onLogout()
      return
    }
    if (listed.status !== 200 || !listed.body) {
      setError('没有读到成员目录。')
      return
    }
    setDirectory(listed.body)
    setSelectedId((current) => current ?? listed.body?.[0]?.id)
  }, [onLogout, token])

  useEffect(() => {
    void load()
  }, [load])

  const selected = directory.find((user) => user.id === selectedId) ?? null
  const canAssign = account?.role === 'admin' || account?.role === 'owner'

  const save = async () => {
    if (!selected) {
      setError('先选择一个成员。')
      return
    }
    const parsed = Number(gib)
    if (!Number.isFinite(parsed) || parsed < 0) {
      setError('配额要写成 GiB 数字。')
      return
    }
    setError('')
    setNotice('')
    setIsSaving(true)
    try {
      const quotaBytes = Math.floor(parsed * GIBIBYTE)
      const result = await assignQuota(token, selected.id, quotaBytes)
      if (result.status === 401) {
        onLogout()
        return
      }
      if (result.status !== 200) {
        setError(result.message || '配额没有保存。不足 1 GiB 的分配会被拒绝。')
        return
      }
      setNotice(`已保存 ${quotaBytes.toLocaleString('zh-CN')} 字节。${UNIT}。`)
      await load()
    } catch {
      setError('配额没有保存。')
    } finally {
      setIsSaving(false)
    }
  }

  return (
    <AccountFrame
      section="quota"
      onSection={onSection}
      title="成员配额"
      subtitle={account?.username ? `当前用户 ${account.username}` : '正在读取账号'}
      onLogout={onLogout}
    >
      <VStack gap={4}>
        <Text type="body">{UNIT}。分配从 1 GiB 起，和 storage_quota_bytes 使用同一个 1024³ 单位。用量超过配额的上传会被拒绝；恰好用完剩余空间的文件可以上传。</Text>
        {error ? <Banner status="error" title={error} container="section" /> : null}
        {notice ? <Banner status="success" title={notice} container="section" /> : null}
        {account ? (
          <Text type="body" color="secondary">
            {`我的配额 ${formatBytes(account.quotaBytes)}，已用 ${formatBytes(account.usedBytes)}。`}
          </Text>
        ) : null}
        {canAssign ? (
          <VStack gap={3}>
            <Selector
              label="成员"
              options={directory.map((user) => ({value: user.id, label: user.username}))}
              value={selectedId}
              onChange={(value) => setSelectedId(value)}
              placeholder="选择成员"
              emptyText="还没有成员"
              width="100%"
            />
            {selected ? (
              <Text type="body" color="secondary">
                {`${selected.username} 当前配额 ${formatBytes(selected.quotaBytes)}，已用 ${formatBytes(selected.usedBytes)}。`}
              </Text>
            ) : null}
            <TextInput
              label="配额（GiB）"
              description="1 表示 1,073,741,824 字节。小于 1 的值会发给服务端并被拒绝。"
              value={gib}
              onChange={setGib}
              inputMode="decimal"
              width="100%"
            />
            <Button label="保存配额" variant="primary" isLoading={isSaving} onClick={() => void save()} />
          </VStack>
        ) : (
          <Text type="body">配额由管理员分配。这里只显示你自己的配额和用量。</Text>
        )}
      </VStack>
    </AccountFrame>
  )
}
