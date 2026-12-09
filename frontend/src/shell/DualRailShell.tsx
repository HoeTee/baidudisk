import { Outlet, useLocation } from 'react-router-dom';
import { motion } from 'motion/react';
import { PrimaryRail } from './PrimaryRail';
import { SecondaryRail } from './SecondaryRail';
import { TransferDrawer } from '../components/TransferDrawer';
import { TransferStrip } from '../components/TransferStrip';
import { spring } from '../lib/ui';

/**
 * Baidu dual-rail layout: 68px icon rail + 204px category rail + floating workspace.
 * The transfer strip and drawer are mounted here, beside the route-keyed workspace,
 * so switching folders or sections never interrupts an upload or hides its history.
 */
export function DualRailShell() {
  const location = useLocation();
  return (
    <div className="shell">
      <PrimaryRail />
      <SecondaryRail />
      <motion.main
        key={location.pathname}
        className="workspace"
        initial={{ opacity: 0, y: 6 }}
        animate={{ opacity: 1, y: 0 }}
        exit={{ opacity: 0, y: -4 }}
        transition={spring}
      >
        <Outlet />
      </motion.main>
      <TransferStrip />
      <TransferDrawer />
    </div>
  );
}
