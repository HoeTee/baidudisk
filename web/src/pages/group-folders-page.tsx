import {useCallback, useEffect, useState} from 'react'
import {VStack} from '@astryxdesign/core/Layout'
import {Text} from '@astryxdesign/core/Text'
import {Button} from '@astryxdesign/core/Button'
import {Banner} from '@astryxdesign/core/Banner'
import {List, ListItem} from '@astryxdesign/core/List'
import {Selector} from '@astryxdesign/core/Selector'
import {TextInput} from '@astryxdesign/core/TextInput'
import AccountFrame from './account-frame'
import type {Section} from './section-tabs'
import {
  MEMBER_LEVELS,
  addFolderMember,
  createGroupFolder,
  currentAccount,
  levelLabel,
  listDirectory,
  listFolderGrants,
  listGroupFolders,
  type Account,
  type DirectoryUser,
  type FolderGrant,
  type GroupFolder,
} from '../session'

export default function GroupFoldersPage({
  token,
  onLogout,
  onSection,
}: {
  token: string
  onLogout: () => void
  onSection: (value: Section) => void
}) {
  const [account, setAccount] = useState<Account | null>(null)
  const [folders, setFolders] = useState<GroupFolder[]>([])
  const [selectedId, setSelectedId] = useState<string | undefined>(undefined)
  const [name, setName] = useState('')
  const [directory, setDirectory] = useState<DirectoryUser[]>([])
  const [memberId, setMemberId] = useState<string | undefined>(undefined)
  const [role, setRole] = useState<string | undefined>('bd_view_only')
  const [grants, setGrants] = useState<FolderGrant[]>([])
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [isSaving, setIsSaving] = useState(false)

  const loadGrants = useCallback(
    async (driveId: string) => {
      const listed = await listFolderGrants(token, driveId)
      if (listed.status === 401) {
        onLogout()
        return
      }
      setGrants(listed.body ?? [])
    },
    [onLogout, token],
  )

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
    const listed = await listGroupFolders(token)
    if (listed.status === 401) {
      onLogout()
      return
    }
    if (listed.status !== 200 || !listed.body) {
      setError('没有读到群组文件夹。')
      return
    }
    setFolders(listed.body)
    const nextId = listed.body[0]?.id
    setSelectedId((current) => current ?? nextId)
    if (me.body.role === 'admin' || me.body.role === 'owner') {
      const people = await listDirectory(token)
      if (people.status === 200 && people.body) {
        setDirectory(people.body)
        setMemberId((current) => current ?? people.body?.[0]?.id)
      }
    }
  }, [onLogout, token])

  useEffect(() => {
    void load()
  }, [load])

  useEffect(() => {
    if (selectedId) {
      void loadGrants(selectedId)
    } else {
      setGrants([])
    }
  }, [loadGrants, selectedId])

  const canManage = account?.role === 'admin' || account?.role === 'owner'
  const names = new Map(directory.map((user) => [user.id, user.username]))

  const create = async () => {
    if (!account || !name.trim()) {
      setError('先填写群组文件夹名称。')
      return
    }
    setError('')
    setNotice('')
    setIsSaving(true)
    try {
      const result = await createGroupFolder(token, name.trim(), account.id)
      if (result.status === 401) {
        onLogout()
        return
      }
      if (result.status !== 201) {
        setError(result.message || '群组文件夹没有创建。每个企业最多 200 个。')
        return
      }
      setName('')
      setNotice('群组文件夹已创建。')
      await load()
    } catch {
      setError('群组文件夹没有创建。')
    } finally {
      setIsSaving(false)
    }
  }

  const grant = async () => {
    if (!selectedId || !memberId || !role) {
      setError('先选择文件夹、成员和权限。')
      return
    }
    setError('')
    setNotice('')
    setIsSaving(true)
    try {
      const result = await addFolderMember(token, selectedId, memberId, role)
      if (result.status === 401) {
        onLogout()
        return
      }
      if (result.status !== 201) {
        setError(result.message || '成员权限没有保存。')
        return
      }
      setNotice('成员权限已保存。')
      await loadGrants(selectedId)
    } catch {
      setError('成员权限没有保存。')
    } finally {
      setIsSaving(false)
    }
  }

  return (
    <AccountFrame
      section="groups"
      onSection={onSection}
      title="群组文件夹"
      subtitle={account?.username ? `当前用户 ${account.username}` : '正在读取账号'}
      onLogout={onLogout}
    >
      <VStack gap={4}>
        <Text type="body">
          每个企业最多 200 个群组文件夹。成员按自己的权限使用同一文件夹：可管理、可分享下载、仅查看、仅上传、编辑。列表只包含你有权查看的文件夹。
        </Text>
        <Text type="body" color="secondary">{`当前可见 ${folders.length} 个，上限 200。`}</Text>
        {error ? <Banner status="error" title={error} container="section" /> : null}
        {notice ? <Banner status="success" title={notice} container="section" /> : null}
        {canManage ? (
          <VStack gap={3}>
            <TextInput label="新群组文件夹" value={name} onChange={setName} width="100%" onEnter={() => void create()} />
            <Button label="创建" variant="primary" isLoading={isSaving} onClick={() => void create()} />
          </VStack>
        ) : null}
        {folders.length === 0 ? (
          <Text type="body">还没有你能查看的群组文件夹。</Text>
        ) : (
          <List hasDividers>
            {folders.map((folder) => (
              <ListItem
                key={folder.id}
                label={folder.name}
                description={folder.id === selectedId ? '当前选中' : '群组文件夹'}
                endContent={<Button label="打开" onClick={() => setSelectedId(folder.id)} />}
              />
            ))}
          </List>
        )}
        {canManage && selectedId ? (
          <VStack gap={3}>
            <Selector
              label="成员"
              options={directory.map((user) => ({value: user.id, label: user.username}))}
              value={memberId}
              onChange={(value) => setMemberId(value)}
              placeholder="选择成员"
              emptyText="还没有成员"
              width="100%"
            />
            <Selector
              label="权限"
              options={MEMBER_LEVELS.map((level) => ({value: level.value, label: level.label}))}
              value={role}
              onChange={(value) => setRole(value)}
              width="100%"
            />
            <Button label="授予权限" isLoading={isSaving} onClick={() => void grant()} />
          </VStack>
        ) : null}
        {grants.length > 0 ? (
          <List hasDividers>
            {grants.map((grantRow) => (
              <ListItem
                key={grantRow.id}
                label={names.get(grantRow.subjectId) ?? grantRow.subjectId}
                description={levelLabel(grantRow.role)}
              />
            ))}
          </List>
        ) : null}
      </VStack>
    </AccountFrame>
  )
}
