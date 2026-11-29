import {useCallback, useEffect, useState} from 'react'
import {HStack, Layout, LayoutContent, LayoutHeader, VStack} from '@astryxdesign/core/Layout'
import {Heading, Text} from '@astryxdesign/core/Text'
import {Button} from '@astryxdesign/core/Button'
import {Banner} from '@astryxdesign/core/Banner'
import {List, ListItem} from '@astryxdesign/core/List'
import {listOperations, type OperationRecord} from '../lifecycle-api'

const ACTION_LABEL: Record<string, string> = {
  upload: '上传',
  download: '下载',
  delete: '删除',
}

export default function OperationsPage({
  token,
  onBack,
  onLogout,
}: {
  token: string
  onBack: () => void
  onLogout: () => void
}) {
  const [items, setItems] = useState<OperationRecord[]>([])
  const [error, setError] = useState('')

  const load = useCallback(async () => {
    const listed = await listOperations(token)
    if (listed.status === 401) {
      onLogout()
      return
    }
    if (listed.status !== 200) {
      setError('读取操作记录失败。')
      return
    }
    setError('')
    setItems(listed.items)
  }, [onLogout, token])

  useEffect(() => {
    void load()
  }, [load])

  return (
    <Layout
      height="fill"
      contentWidth={1000}
      header={
        <LayoutHeader hasDivider padding={4}>
          <HStack gap={4} vAlign="center" wrap="wrap">
            <Heading level={1}>操作记录</Heading>
            <Button label="返回文件" onClick={onBack} />
            <Button label="退出" onClick={onLogout} />
          </HStack>
        </LayoutHeader>
      }
      content={
        <LayoutContent role="main">
          <VStack gap={4}>
            <Text type="body" color="secondary">
              这里只显示你自己完成的上传、下载和删除。
            </Text>
            {error ? <Banner status="error" title={error} container="section" /> : null}
            {items.length === 0 ? (
              <Text type="body">还没有操作记录。</Text>
            ) : (
              <List hasDividers>
                {items.map((item) => (
                  <ListItem
                    key={item.id}
                    label={`${ACTION_LABEL[item.action] ?? item.action} ${item.resource_name}`}
                    description={
                      <Text type="supporting">
                        {`${item.created_at}${item.byte_count == null ? '' : `，${item.byte_count} 字节`}`}
                      </Text>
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
