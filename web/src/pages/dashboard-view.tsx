import {useCallback, useEffect, useState} from 'react'
import {VStack} from '@astryxdesign/core/Layout'
import {Text, Heading} from '@astryxdesign/core/Text'
import {Button} from '@astryxdesign/core/Button'
import {Banner} from '@astryxdesign/core/Banner'
import {Table} from '@astryxdesign/core/Table'
import {shareDashboard, shareMessage, type DashShare} from '../session'

const columns = [
  {key: 'id', header: '分享'},
  {key: 'item_kind', header: '类型'},
  {key: 'preview_count', header: '预览'},
  {key: 'download_count', header: '下载'},
  {key: 'save_count', header: '保存'},
]

export default function DashboardView({
  token,
  onLogout,
}: {
  token: string
  onLogout: () => void
}) {
  const [rows, setRows] = useState<DashShare[]>([])
  const [error, setError] = useState('')
  const [isLoading, setIsLoading] = useState(false)

  const load = useCallback(async () => {
    setError('')
    setIsLoading(true)
    try {
      const result = await shareDashboard(token)
      if (result.status === 401) {
        onLogout()
        return
      }
      if (!result.ok) {
        setError(shareMessage(result.errorType, result.status))
        setRows([])
        return
      }
      setRows(result.shares)
    } catch {
      setError('请求没有完成。')
    } finally {
      setIsLoading(false)
    }
  }, [onLogout, token])

  useEffect(() => {
    void load()
  }, [load])

  return (
    <VStack gap={4}>
      <Heading level={2}>分享统计</Heading>
      <Text type="body" color="secondary">
        预览在允许并返回信息时计数，同一人和同一分享在 60 秒内只计一次。下载只在完整文件返回时计数。保存只在复制成功并且出现在接收人文件夹时计数。
      </Text>
      {error ? <Banner status="error" title={error} container="section" /> : null}
      <Button label="刷新" isLoading={isLoading} onClick={() => void load()} />
      <Table
        data={rows}
        columns={columns}
        idKey="id"
        emptyState={<Text type="body">还没有可见的分享。</Text>}
      />
    </VStack>
  )
}
