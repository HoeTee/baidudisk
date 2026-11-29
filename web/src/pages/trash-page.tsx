import {useCallback, useEffect, useState} from 'react'
import {HStack, Layout, LayoutContent, LayoutHeader, VStack} from '@astryxdesign/core/Layout'
import {Heading, Text} from '@astryxdesign/core/Text'
import {Button} from '@astryxdesign/core/Button'
import {Banner} from '@astryxdesign/core/Banner'
import {List, ListItem} from '@astryxdesign/core/List'
import {listTrash, restoreTrash, type TrashItem} from '../lifecycle-api'

export default function TrashPage({
  token,
  onBack,
  onLogout,
}: {
  token: string
  onBack: () => void
  onLogout: () => void
}) {
  const [items, setItems] = useState<TrashItem[]>([])
  const [error, setError] = useState('')
  const [busyId, setBusyId] = useState<string | null>(null)

  const load = useCallback(async () => {
    const listed = await listTrash(token)
    if (listed.status === 401) {
      onLogout()
      return
    }
    if (listed.status !== 200) {
      setError('读取回收站失败。')
      return
    }
    setError('')
    setItems(listed.items)
  }, [onLogout, token])

  useEffect(() => {
    void load()
  }, [load])

  const restore = async (item: TrashItem) => {
    setBusyId(item.id)
    setError('')
    try {
      const result = await restoreTrash(token, item.id)
      if (result.status === 401) {
        onLogout()
        return
      }
      if (result.status !== 200) {
        setError('恢复没有完成。')
        return
      }
      await load()
    } finally {
      setBusyId(null)
    }
  }

  return (
    <Layout
      height="fill"
      contentWidth={1000}
      header={
        <LayoutHeader hasDivider padding={4}>
          <HStack gap={4} vAlign="center" wrap="wrap">
            <Heading level={1}>回收站</Heading>
            <Button label="返回文件" onClick={onBack} />
            <Button label="退出" onClick={onLogout} />
          </HStack>
        </LayoutHeader>
      }
      content={
        <LayoutContent role="main">
          <VStack gap={4}>
            <Text type="body" color="secondary">
              删除的文件会在这里保留 90 天，到期后清理任务会永久删除。
            </Text>
            {error ? <Banner status="error" title={error} container="section" /> : null}
            {items.length === 0 ? (
              <Text type="body">回收站是空的。</Text>
            ) : (
              <List hasDividers>
                {items.map((item) => (
                  <ListItem
                    key={item.id}
                    label={item.name}
                    description={
                      <Text type="supporting">{`保留到 ${item.expiresAt}。删除于 ${item.trashedAt}`}</Text>
                    }
                    endContent={
                      <Button
                        label="恢复"
                        variant="primary"
                        isLoading={busyId === item.id}
                        onClick={() => void restore(item)}
                      />
                    }
                  />
                ))}
              </List>
            )}
          </VStack>
        </LayoutContent>
      }
    />
  )
}
